package meilisearch

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"github.com/stretchr/testify/require"
)

func TestSearchKeepsExactSKUsAndUniqueHybridCandidates(t *testing.T) {
	var requests []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "Bearer search", r.Header.Get("Authorization"))
		var body map[string]any
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		requests = append(requests, body)
		if body["filter"] != nil {
			_, _ = w.Write([]byte(`{"hits":[{"product_id":1}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"hits":[{"product_id":2},{"product_id":1}]}`))
	}))
	defer server.Close()
	client, err := New(Config{URL: server.URL, Index: "catalog", Embedder: "products", Limit: 5, ExpandBelow: 3}, "search")
	require.NoError(t, err)
	ids, err := client.Search(context.Background(), entities.CatalogQuery{SKU: "001-A", Specific: "annual renewal", Broad: "renewal"})
	require.NoError(t, err)
	require.Equal(t, []int64{1, 2}, ids)
	require.Len(t, requests, 3)
	require.Equal(t, `sku = "001-A"`, requests[0]["filter"])
	require.Equal(t, "products", requests[1]["hybrid"].(map[string]any)["embedder"])
}
