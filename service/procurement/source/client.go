package source

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"sync"
	"time"
)

// NewPublicClient checks the resolved destination on every dial, including redirects.
func NewPublicClient(timeout, spacing time.Duration) *http.Client {
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return dialPublic(ctx, dialer, network, addr)
		},
		ForceAttemptHTTP2:   true,
		IdleConnTimeout:     90 * time.Second,
		TLSHandshakeTimeout: 10 * time.Second,
		MaxIdleConnsPerHost: 4,
	}
	client := &http.Client{Transport: transport, Timeout: timeout}
	if spacing > 0 {
		client.Transport = &limitedTransport{base: transport, interval: spacing}
	}

	return client
}

func dialPublic(ctx context.Context, dialer *net.Dialer, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("reading source address: %w", err)
	}
	if port != "443" && port != "80" {
		return nil, errors.New("source URL must use a public HTTP port")
	}

	ipAddresses, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, fmt.Errorf("resolving source host: %w", err)
	}

	carrierNetwork := netip.MustParsePrefix("100.64.0.0/10")
	for _, ip := range ipAddresses {
		ip = ip.Unmap()
		if !ip.IsGlobalUnicast() || ip.IsPrivate() || carrierNetwork.Contains(ip) {
			continue
		}

		conn, connectErr := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if connectErr == nil {
			return conn, nil
		}
		err = connectErr
	}
	if err != nil {
		return nil, fmt.Errorf("connecting to source host: %w", err)
	}

	return nil, errors.New("source address has no public IP")
}

type limitedTransport struct {
	base     http.RoundTripper
	interval time.Duration
	mu       sync.Mutex
	next     time.Time
}

func (t *limitedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := t.wait(req.Context()); err != nil {
		return nil, err
	}

	response, err := t.base.RoundTrip(req)
	if err != nil {
		return nil, fmt.Errorf("calling marketplace: %w", err)
	}
	if response.StatusCode == http.StatusTooManyRequests {
		t.deferUntil(time.Now().Add(retryDelay(response)))
	}

	return response, nil
}

func (t *limitedTransport) wait(ctx context.Context) error {
	for {
		t.mu.Lock()
		wait := time.Until(t.next)
		if wait <= 0 {
			t.next = time.Now().Add(t.interval)
			t.mu.Unlock()

			return nil
		}
		t.mu.Unlock()

		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func (t *limitedTransport) deferUntil(next time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()

	if next.After(t.next) {
		t.next = next
	}
}
