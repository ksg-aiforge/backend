// Package catalog holds the network side of the catalog import: the page downloader and the sitemap seeder.
package catalog

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"

	"git.limits.run/ksg/ai_forge/backend/service/procurement/source"
)

// Fetcher downloads card pages. The client decides how fast: give it source.NewPublicClientWithConns.
// Accept-Encoding is left to the transport, which unpacks gzip by itself.
type Fetcher struct {
	client    *http.Client
	userAgent string
}

func NewFetcher(client *http.Client, userAgent string) *Fetcher {
	return &Fetcher{client: client, userAgent: userAgent}
}

// Fetch returns the page body; any answer other than 200 comes back as *source.HTTPError.
func (f *Fetcher) Fetch(ctx context.Context, pageURL string) ([]byte, error) {
	address, err := url.Parse(pageURL)
	if err != nil || address.Host == "" {
		return nil, errors.New("catalog page address is not a valid URL")
	}

	headers := http.Header{}
	headers.Set("Accept", "text/html")
	if f.userAgent != "" {
		headers.Set("User-Agent", f.userAgent)
	}

	response, _, err := source.Fetch(
		ctx,
		f.client,
		source.HTTPRequest{Method: http.MethodGet, URL: address, Headers: headers},
	)
	if err != nil {
		return nil, fmt.Errorf("fetching catalog page: %w", err)
	}

	return response.Data, nil
}
