package meilisearch

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

const model = "openai/text-embedding-3-small"

type Document struct {
	ID       int64  `json:"product_id"`
	SKU      string `json:"sku"`
	Name     string `json:"name"`
	Vendor   string `json:"vendor"`
	Kind     string `json:"type"`
	Category string `json:"category"`
	Text     string `json:"embedding_text"`
}

func ProductDocument(p entities.CatalogProduct) Document {
	fields := []string{p.Name, p.Vendor, p.SKU, p.Category1, p.Category2}
	for _, kv := range p.Params {
		if kv.Name != "" && kv.Value != "" {
			fields = append(fields, kv.Name+": "+kv.Value)
		}
	}
	fields = append(fields, p.Description)
	lines := make([]string, 0, len(fields))
	for _, v := range fields {
		if v = strings.TrimSpace(v); v != "" {
			lines = append(lines, v)
		}
	}
	return Document{p.ProductID, p.SKU, p.Name, p.Vendor, p.Type, p.Category2, strings.Join(lines, "\n")}
}
func (s *Storage) Identity() string {
	return fmt.Sprintf("%s/%s/%s/%d/v1", s.cfg.Index, s.cfg.Embedder, model, s.cfg.TemplateBytes)
}
func (s *Storage) Reset(ctx context.Context, providerKey string) error {
	if providerKey == "" {
		return errors.New("embedding key required")
	}
	var current struct{ UID string }
	err := s.call(ctx, "GET", s.indexPath(), nil, &current)
	var remote httpError
	switch {
	case err == nil:
		if err = s.task(ctx, "DELETE", s.indexPath(), nil); err != nil {
			return err
		}
	case errors.As(err, &remote) && remote.status == 404 && remote.code == "index_not_found":
	default:
		return err
	}
	if err = s.task(
		ctx,
		"POST",
		"/indexes",
		map[string]string{"uid": s.cfg.Index, "primaryKey": "product_id"},
	); err != nil {
		return err
	}
	embed := map[string]any{
		"source":                   "rest",
		"url":                      s.embeddingEndpoint,
		"apiKey":                   providerKey,
		"dimensions":               1536,
		"documentTemplate":         "{{doc.embedding_text}}",
		"documentTemplateMaxBytes": s.cfg.TemplateBytes,
		"request": map[string]any{
			"model": model,
			"input": []string{"{{text}}", "{{..}}"},
		},
		"response": map[string]any{"data": []any{map[string]string{"embedding": "{{embedding}}"}, "{{..}}"}},
	}
	return s.task(
		ctx,
		"PATCH",
		s.indexPath()+"/settings",
		map[string]any{
			"embedders":            map[string]any{s.cfg.Embedder: embed},
			"filterableAttributes": []string{"sku"},
			"searchableAttributes": []string{"name", "sku", "vendor", "embedding_text"},
		},
	)
}
func (s *Storage) Upload(ctx context.Context, docs []Document) error {
	return s.task(ctx, "POST", s.indexPath()+"/documents", docs)
}
func (s *Storage) Verify(ctx context.Context, count int64, probe Document) error {
	var stats struct {
		NumberOfDocuments         int64
		NumberOfEmbeddedDocuments int64
	}
	if err := s.call(ctx, "GET", s.indexPath()+"/stats", nil, &stats); err != nil {
		return err
	}
	if count < 1 || stats.NumberOfDocuments != count || stats.NumberOfEmbeddedDocuments != count {
		return fmt.Errorf(
			"index verification: expected %d, documents %d, embedded %d",
			count,
			stats.NumberOfDocuments,
			stats.NumberOfEmbeddedDocuments,
		)
	}
	if probe.SKU != "" {
		ids, e := s.Search(ctx, entities.CatalogQuery{SKU: probe.SKU})
		if e != nil {
			return e
		}
		if !slices.Contains(ids, probe.ID) {
			return errors.New("exact SKU verification did not return the indexed product")
		}
	}
	ids, err := s.Search(ctx, entities.CatalogQuery{Specific: probe.Name})
	if err != nil {
		return err
	}
	if len(ids) == 0 {
		return errors.New("hybrid verification returned no candidates")
	}
	return nil
}
