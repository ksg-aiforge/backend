package meilisearch

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

func TestRealSearchEngine(t *testing.T) {
	endpoint := os.Getenv("TEST_MEILI_URL")
	if endpoint == "" {
		t.Skip("set TEST_MEILI_URL for an isolated local Meilisearch")
	}
	key := os.Getenv("TEST_MEILI_KEY")
	embed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			Input []string `json:"input"`
		}
		if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		var data []map[string]any
		for i, text := range q.Input {
			v := make([]float64, 1536)
			v[0] = 1
			if strings.Contains(text, "Антивирус") {
				v[0] = 0
				v[1] = 1
			}
			data = append(data, map[string]any{"embedding": v, "index": i})
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	defer embed.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	c, err := New(Config{URL: endpoint, Index: "test_" + strings.ToLower(rand.Text()), Embedder: "catalog"}, key)
	require.NoError(t, err)
	c.embeddingEndpoint = embed.URL
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		_ = c.task(cleanup, "DELETE", c.indexPath(), nil)
	})
	require.NoError(t, c.Reset(ctx, "local-test-only"))
	docs := []Document{
		{ID: 1, SKU: "001-A", Name: "Антивирус", Text: "Антивирус"},
		{ID: 2, SKU: "001-B", Name: "Офис", Text: "Офис"},
	}
	require.NoError(t, c.Upload(ctx, docs))
	require.NoError(t, c.Verify(ctx, 2, docs[0]))
	ids, err := c.Search(ctx, entities.CatalogQuery{SKU: "001-A"})
	require.NoError(t, err)
	require.Equal(t, []int64{1}, ids)
}
