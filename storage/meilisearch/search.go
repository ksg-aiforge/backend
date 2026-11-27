package meilisearch

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

func (s *Storage) hits(ctx context.Context, body map[string]any) ([]int64, error) {
	body["attributesToRetrieve"] = []string{"product_id"}
	var resp struct {
		Hits []struct {
			ID int64 `json:"product_id"`
		} `json:"hits"`
	}
	if err := s.call(ctx, "POST", s.indexPath()+"/search", body, &resp); err != nil {
		return nil, err
	}
	ids := make([]int64, 0, len(resp.Hits))
	for _, h := range resp.Hits {
		if h.ID <= 0 {
			return nil, errors.New("invalid catalog hit")
		}
		ids = append(ids, h.ID)
	}
	return ids, nil
}
func (s *Storage) exact(ctx context.Context, sku string) ([]int64, error) {
	quoted, err := json.Marshal(sku)
	if err != nil {
		return nil, err
	}
	const pageSize = 100
	var ids []int64
	for offset := 0; offset < 1000; offset += pageSize {
		page, e := s.hits(ctx, map[string]any{"filter": "sku = " + string(quoted), "limit": pageSize, "offset": offset})
		if e != nil {
			return nil, e
		}
		ids = append(ids, page...)
		if len(page) < pageSize {
			return ids, nil
		}
	}
	return nil, errors.New("exact SKU exceeds the index pagination window")
}
func (s *Storage) Search(ctx context.Context, q entities.CatalogQuery) ([]int64, error) {
	var ids []int64
	if q.SKU != "" {
		var err error
		ids, err = s.exact(ctx, q.SKU)
		if err != nil {
			return nil, err
		}
	}
	seen := make(map[int64]bool, len(ids))
	for _, id := range ids {
		seen[id] = true
	}
	textLimit := len(ids) + s.cfg.Limit
	hybrid := func(text string) error {
		page, err := s.hits(
			ctx,
			map[string]any{
				"q":      text,
				"limit":  s.cfg.Limit,
				"hybrid": map[string]any{"embedder": s.cfg.Embedder, "semanticRatio": 0.5},
			},
		)
		if err != nil {
			return err
		}
		for _, id := range page {
			if !seen[id] && len(ids) < textLimit {
				seen[id] = true
				ids = append(ids, id)
			}
		}
		return nil
	}
	if strings.TrimSpace(q.Specific) != "" {
		if err := hybrid(q.Specific); err != nil {
			return nil, err
		}
	}
	if len(ids) < s.cfg.ExpandBelow && strings.TrimSpace(q.Broad) != "" && q.Broad != q.Specific {
		if err := hybrid(q.Broad); err != nil {
			return nil, err
		}
	}
	return ids, nil
}
