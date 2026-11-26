package source

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestPublicClientRejectsLoopbackAttachment(t *testing.T) {
	var accessed atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		accessed.Store(true)
	}))
	t.Cleanup(server.Close)

	client := NewPublicClient(time.Second, 0)
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL, nil)
	require.NoError(t, err)
	_, err = client.Do(request)

	require.Error(t, err)
	require.False(t, accessed.Load())
}
