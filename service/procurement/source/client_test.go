package source

import (
	"context"
	"crypto/x509"
	"net"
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

func TestHostTLSClientIsolatesTrustAndRejectsRedirect(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "https://other.example.com/file", http.StatusFound)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)

	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	client := NewPublicClient(time.Second, 0)
	scoped := NewHostTLSClient(client, "example.com", roots)
	dial := func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
	}
	client.Transport.(*http.Transport).DialContext = dial
	scoped.Transport.(*hostTLSTransport).base.(*http.Transport).DialContext = dial
	t.Cleanup(scoped.CloseIdleConnections)
	t.Cleanup(client.CloseIdleConnections)

	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://example.com:443/file", nil)
	require.NoError(t, err)
	response, err := scoped.Do(request)
	require.NoError(t, err)
	require.NoError(t, response.Body.Close())
	require.Equal(t, http.StatusNoContent, response.StatusCode)

	_, err = client.Do(request)
	var unknownCA x509.UnknownAuthorityError
	require.ErrorAs(t, err, &unknownCA)

	redirect, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://example.com/redirect", nil)
	require.NoError(t, err)
	_, err = scoped.Do(redirect)
	require.ErrorContains(t, err, "requires HTTPS on example.com")

	request.Host = "other.example.com"
	_, err = scoped.Do(request)
	require.ErrorContains(t, err, "requires HTTPS on example.com")
}
