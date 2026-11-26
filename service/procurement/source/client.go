package source

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"time"
)

// NewPublicClient checks the resolved destination on every dial, including redirects.
func NewPublicClient(timeout time.Duration) *http.Client {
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
	return &http.Client{Transport: transport, Timeout: timeout}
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
