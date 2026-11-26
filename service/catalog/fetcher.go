// Package catalog holds the network side of the catalog import: the page downloader and the sitemap seeder.
package catalog

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"git.limits.run/ksg/ai_forge/backend/service/procurement/source"
)

// DefaultMaxBodyBytes caps one card page. source.Fetch would read up to 8 MiB per request, which the memory
// budget of 16 workers does not allow; real cards are well below this.
const DefaultMaxBodyBytes = 3 << 20

// ErrRedirected means the site answered with a redirect to a different page (another path, or another host).
// A redirect that only changes the query, such as ?redirect=1, or the trailing slash does not count.
var ErrRedirected = errors.New("catalog page redirected to another page")

// RedirectError carries the address the redirects ended at; it matches ErrRedirected.
type RedirectError struct {
	FinalURL string
}

func (e *RedirectError) Error() string { return "catalog page redirected to " + e.FinalURL }

func (e *RedirectError) Is(target error) bool { return target == ErrRedirected }

// Fetcher downloads card pages. The client decides how fast: give it source.NewPublicClientWithConns.
// Accept-Encoding is left to the transport, which unpacks gzip by itself.
type Fetcher struct {
	client    *http.Client
	userAgent string
	maxBody   int64
}

// FetcherOption tunes a Fetcher.
type FetcherOption func(*Fetcher)

// WithMaxBodyBytes sets the page size limit; a non-positive value keeps DefaultMaxBodyBytes.
func WithMaxBodyBytes(limit int64) FetcherOption {
	return func(f *Fetcher) {
		if limit > 0 {
			f.maxBody = limit
		}
	}
}

func NewFetcher(client *http.Client, userAgent string, options ...FetcherOption) *Fetcher {
	fetcher := &Fetcher{client: client, userAgent: userAgent, maxBody: DefaultMaxBodyBytes}
	for _, option := range options {
		option(fetcher)
	}

	return fetcher
}

// Fetch returns the page body; a redirect to another page comes back as ErrRedirected (see RedirectError); any answer other than 200 comes back as *source.HTTPError, a body above the
// limit as source.ErrBodyTooLarge.
func (f *Fetcher) Fetch(ctx context.Context, pageURL string) ([]byte, error) {
	address, err := url.Parse(pageURL)
	if err != nil || address.Host == "" {
		return nil, errors.New("catalog page address is not a valid URL")
	}

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address.String(), nil)
	if err != nil {
		return nil, errors.New("building catalog page request")
	}
	request.Header.Set("Accept", "text/html")
	if f.userAgent != "" {
		request.Header.Set("User-Agent", f.userAgent)
	}

	response, err := f.client.Do(request)
	if err != nil {
		var requestError *url.Error
		if errors.As(err, &requestError) {
			err = requestError.Err
		}

		return nil, fmt.Errorf("fetching catalog page: %w", err)
	}
	defer func() { _ = response.Body.Close() }()

	if final := response.Request; final != nil && final.URL != nil && movedElsewhere(address, final.URL) {
		return nil, fmt.Errorf("fetching catalog page: %w", &RedirectError{FinalURL: final.URL.String()})
	}

	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetching catalog page: %w", source.ResponseError(response))
	}

	body, err := source.ReadBody(response.Body, f.maxBody)
	if err != nil {
		return nil, fmt.Errorf("fetching catalog page: %w", err)
	}

	return body, nil
}

// movedElsewhere tells whether the redirects led to another page: a different host or path. The query and
// the trailing slash are ignored.
func movedElsewhere(requested, final *url.URL) bool {
	if !strings.EqualFold(requested.Host, final.Host) {
		return true
	}

	return strings.TrimRight(requested.Path, "/") != strings.TrimRight(final.Path, "/")
}
