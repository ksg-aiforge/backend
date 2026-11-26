package catalog_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	catalog "git.limits.run/ksg/ai_forge/backend/service/catalog"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source"
)

func TestFetcherBodyLimitAndStatus(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/ok", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("0123456789")) })
	mux.HandleFunc("/big", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("x", 11)))
	})
	mux.HandleFunc("/gone", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) })

	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	fetcher := catalog.NewFetcher(server.Client(), "test-agent", catalog.WithMaxBodyBytes(10))

	body, err := fetcher.Fetch(context.Background(), server.URL+"/ok")
	if err != nil || string(body) != "0123456789" {
		t.Fatalf("body at the limit: %q, %v", body, err)
	}

	if _, err = fetcher.Fetch(context.Background(), server.URL+"/big"); !errors.Is(err, source.ErrBodyTooLarge) {
		t.Fatalf("oversized body: %v", err)
	}

	var httpErr *source.HTTPError
	if _, err = fetcher.Fetch(context.Background(), server.URL+"/gone"); !errors.As(err, &httpErr) ||
		httpErr.Status != http.StatusForbidden {

		t.Fatalf("status error: %v", err)
	}

	if catalog.DefaultMaxBodyBytes != 3<<20 {
		t.Fatalf("default limit %d", catalog.DefaultMaxBodyBytes)
	}
}
