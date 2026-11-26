package qualification

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestOpenRouterSession(t *testing.T) {
	requests := make(chan map[string]any, 2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]any
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		requests <- payload
		_, _ = io.WriteString(
			w,
			"{\"model\":\"openai/gpt-oss-20b\",\"choices\":[{\"finish_reason\":\"stop\",\"message\":{\"content\":\"{\\\"findings\\\":[]}\"}}],\"usage\":{\"prompt_tokens_details\":{\"cached_tokens\":0}}}",
		)
	}))
	defer srv.Close()

	endpoint, err := url.Parse(srv.URL)
	require.NoError(t, err)
	model := NewOpenRouter(srv.Client(), endpoint, "test-key", "v1")
	for _, lot := range []string{"first", "second"} {
		_, usage, callErr := model.Assess(t.Context(), ModelRequest{LotID: lot})
		require.NoError(t, callErr)
		require.NotNil(t, usage.CachedTokens)
		require.Zero(t, *usage.CachedTokens)
	}
	first, second := <-requests, <-requests
	require.NotEmpty(t, first["session_id"])
	require.Equal(t, first["session_id"], second["session_id"])
	require.Equal(t, map[string]any{"require_parameters": true}, first["provider"])
}
