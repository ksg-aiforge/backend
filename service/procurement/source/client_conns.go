package source

import (
	"context"
	"net"
	"net/http"
	"time"
)

// NewPublicClientWithConns works like NewPublicClient but keeps up to conns idle connections per host,
// for callers that run many workers against one site.
func NewPublicClientWithConns(timeout, spacing time.Duration, conns int) *http.Client {
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return dialPublic(ctx, dialer, network, addr)
		},
		ForceAttemptHTTP2:   true,
		IdleConnTimeout:     90 * time.Second,
		TLSHandshakeTimeout: 10 * time.Second,
		MaxIdleConnsPerHost: max(conns, 1),
	}
	client := &http.Client{Transport: transport, Timeout: timeout}
	if spacing > 0 {
		client.Transport = &limitedTransport{base: transport, interval: spacing}
	}

	return client
}
