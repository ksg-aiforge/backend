package meilisearch

import (
	"context"
	"encoding/json"
	"git.limits.run/ksg/ai_forge/backend/entities"
	"strings"
)

func (s *Storage) Search(ctx context.Context, q entities.CatalogQuery) ([]int64, error) {
	ids := make([]int64, 0, s.cfg.Limit)
	seen := map[int64]bool{}
	add := func(body map[string]any) error {
		body["limit"] = s.cfg.Limit
		body["attributesToRetrieve"] = []string{"product_id"}
		var resp struct {
			Hits []struct {
				ID int64 `json:"product_id"`
			}
		}
		if err := s.call(ctx, "POST", s.indexPath()+"/search", body, &resp); err != nil {
			return err
		}
		for _, hit := range resp.Hits {
			if hit.ID > 0 && !seen[hit.ID] && len(ids) < s.cfg.Limit {
				seen[hit.ID] = true
				ids = append(ids, hit.ID)
			}
		}
		return nil
	}
	if q.SKU != "" {
		quoted, _ := json.Marshal(q.SKU)
		if err := add(map[string]any{"filter": "sku = " + string(quoted)}); err != nil {
			return nil, err
		}
	}
	hybrid := map[string]any{"embedder": s.cfg.Embedder, "semanticRatio": 0.5}
	if strings.TrimSpace(q.Specific) != "" {
		if err := add(map[string]any{"q": q.Specific, "hybrid": hybrid}); err != nil {
			return nil, err
		}
	}
	if len(ids) < s.cfg.ExpandBelow && strings.TrimSpace(q.Broad) != "" && q.Broad != q.Specific {
		if err := add(map[string]any{"q": q.Broad, "hybrid": hybrid}); err != nil {
			return nil, err
		}
	}
	return ids, nil
}
