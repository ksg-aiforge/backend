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

func TestFetcherRedirects(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/card/", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/family/?redirect=1", http.StatusMovedPermanently)
	})
	mux.HandleFunc("/family/", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("family")) })
	mux.HandleFunc("/same", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("redirect") == "" {
			http.Redirect(w, r, "/same?redirect=1", http.StatusMovedPermanently)

			return
		}
		_, _ = w.Write([]byte("same"))
	})
	mux.HandleFunc("/slash/", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("slash")) })

	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	fetcher := catalog.NewFetcher(server.Client(), "test-agent")

	_, err := fetcher.Fetch(context.Background(), server.URL+"/card/")
	var redirect *catalog.RedirectError
	if !errors.Is(err, catalog.ErrRedirected) || !errors.As(err, &redirect) ||
		redirect.FinalURL != server.URL+"/family/?redirect=1" {

		t.Fatalf("redirect to another path: %v", err)
	}

	body, err := fetcher.Fetch(context.Background(), server.URL+"/same")
	if err != nil || string(body) != "same" {
		t.Fatalf("redirect to the same path with a query: %q, %v", body, err)
	}

	body, err = fetcher.Fetch(context.Background(), server.URL+"/slash")
	if err != nil || string(body) != "slash" {
		t.Fatalf("redirect to the same path with a slash: %q, %v", body, err)
	}
}
