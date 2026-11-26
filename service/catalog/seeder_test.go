package catalog_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/catalog"
)

type seedStore struct {
	mu    sync.Mutex
	files map[string][]entities.CatalogSeedURL
}

func (s *seedStore) SeedFile(
	_ context.Context, file string, urls []entities.CatalogSeedURL, force bool,
) (int, bool, error) {

	s.mu.Lock()
	defer s.mu.Unlock()

	if _, seeded := s.files[file]; seeded && !force {
		return 0, true, nil
	}
	if s.files == nil {
		s.files = map[string][]entities.CatalogSeedURL{}
	}
	s.files[file] = urls

	return len(urls), false, nil
}

func (s *seedStore) SeededFiles(context.Context) (map[string]struct{}, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	keys := make(map[string]struct{}, len(s.files))
	for key := range s.files {
		keys[key] = struct{}{}
	}

	return keys, nil
}

// queued is the number of distinct URLs in the fake queue.
func (s *seedStore) queued() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	unique := map[string]struct{}{}
	for _, urls := range s.files {
		for _, u := range urls {
			unique[u.URL] = struct{}{}
		}
	}

	return len(unique)
}

func urlset(locs ...string) string {
	var out strings.Builder
	out.WriteString(
		`<?xml version="1.0" encoding="UTF-8"?><urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">`,
	)
	for _, loc := range locs {
		fmt.Fprintf(&out, "<url><loc>%s</loc><lastmod>2026-11-01</lastmod></url>", loc)
	}
	out.WriteString("</urlset>")

	return out.String()
}

func newSitemapServer(t *testing.T) (*httptest.Server, *[]string) {
	t.Helper()

	var (
		mu       sync.Mutex
		requests []string
		base     string // The test server address, set once the server is up.
	)
	mux := http.NewServeMux()
	serve := func(path, body string) {
		mux.HandleFunc(path, func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			requests = append(requests, path)
			mu.Unlock()
			_, _ = w.Write([]byte(strings.ReplaceAll(body, "https://store.softline.ru", base)))
		})
	}

	serve("/https-sitemap.xml", `<?xml version="1.0"?><sitemapindex xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">
		<sitemap><loc>https://store.softline.ru/sitemap/softwareProducts-1.xml</loc></sitemap>
		<sitemap><loc>https://store.softline.ru/sitemap/softwareProducts-2.xml</loc></sitemap>
		<sitemap><loc>https://store.softline.ru/sitemap/hardwareProducts.xml</loc></sitemap>
		<sitemap><loc>https://store.softline.ru/sitemap/categories.xml</loc></sitemap>
		<sitemap><loc>https://store.softline.ru/sitemap/softwareProducts-1.xml.gz</loc></sitemap>
	</sitemapindex>`)
	serve("/sitemap/softwareProducts-1.xml", urlset(
		"https://store.softline.ru/kaspersky/kis-1/", "https://store.softline.ru/zoho/zp-2/",
		"https://store.softline.ru/Astralinux/al-3/", "https://store.softline.ru/misc/m-4/",
	))
	serve("/sitemap/softwareProducts-2.xml", urlset("https://store.softline.ru/kaspersky/kes-5/"))
	serve("/sitemap/hardwareProducts.xml", urlset("https://store.softline.ru/canon/c-6/&amp;x"))
	serve("/sitemap/categories.xml", urlset("https://store.softline.ru/category/"))

	server := httptest.NewServer(mux)
	base = server.URL
	t.Cleanup(server.Close)

	return server, &requests
}

func runSeeder(
	t *testing.T,
	server *httptest.Server,
	store *seedStore,
	settings catalog.SeederSettings,
) (catalog.SeedReport, error) {

	t.Helper()

	settings.BaseURL = server.URL
	settings.PriorityVendors = []string{"kaspersky", "astralinux"}

	return catalog.NewSeeder(server.Client(), store, settings).Run(context.Background())
}

func TestSeederQueuesProductFilesWithPriorities(t *testing.T) {
	server, requests := newSitemapServer(t)
	store := &seedStore{}

	report, err := runSeeder(t, server, store, catalog.SeederSettings{})
	if err != nil {
		t.Fatal(err)
	}

	if report.Files != 3 || report.Inserted != 6 || report.Skipped != 0 {
		t.Fatalf("unexpected report %+v", report)
	}
	for _, path := range *requests {
		if strings.Contains(path, "categories") || strings.HasSuffix(path, ".gz") {
			t.Errorf("file %s is not a product sitemap and must not be read", path)
		}
	}

	want := map[string]int{
		server.URL + "/kaspersky/kis-1/": 0,
		server.URL + "/zoho/zp-2/":       1,
		server.URL + "/Astralinux/al-3/": 0,
		server.URL + "/misc/m-4/":        1,
		server.URL + "/kaspersky/kes-5/": 0,
		server.URL + "/canon/c-6/&x":     1,
	}
	got := map[string]int{}
	for _, urls := range store.files {
		for _, u := range urls {
			got[u.URL] = u.Priority
		}
	}
	if len(got) != len(want) {
		t.Fatalf("queued %v, want %v", got, want)
	}
	for u, priority := range want {
		if got[u] != priority {
			t.Errorf("%s: priority %d, want %d", u, got[u], priority)
		}
	}
}

func TestSeederIsIdempotentAndForceRepeats(t *testing.T) {
	server, _ := newSitemapServer(t)
	store := &seedStore{}

	if _, err := runSeeder(t, server, store, catalog.SeederSettings{}); err != nil {
		t.Fatal(err)
	}

	again, err := runSeeder(t, server, store, catalog.SeederSettings{})
	if err != nil {
		t.Fatal(err)
	}
	if again.Inserted != 0 || again.Skipped != 3 {
		t.Fatalf("second run must queue nothing, got %+v", again)
	}

	forced, err := runSeeder(t, server, store, catalog.SeederSettings{Force: true})
	if err != nil {
		t.Fatal(err)
	}
	if forced.Inserted != 6 || forced.Skipped != 0 {
		t.Fatalf("forced run must queue everything again, got %+v", forced)
	}
}

func TestSeederLimitsURLsPerFile(t *testing.T) {
	server, _ := newSitemapServer(t)
	store := &seedStore{}

	report, err := runSeeder(t, server, store, catalog.SeederSettings{SeedLimit: 2})
	if err != nil {
		t.Fatal(err)
	}

	if report.Inserted != 2+1+1 {
		t.Fatalf("inserted %d, want 4 (2 from the first file, 1 from each other)", report.Inserted)
	}
	if got := len(store.files["softwareProducts-1.xml#limit=2"]); got != 2 {
		t.Fatalf("first file queued %d URLs, want 2", got)
	}
	if _, plain := store.files["softwareProducts-1.xml"]; plain {
		t.Fatal("a trial run must not mark the plain file name as seeded")
	}

	full, err := runSeeder(t, server, store, catalog.SeederSettings{})
	if err != nil {
		t.Fatal(err)
	}
	if full.Skipped != 0 || len(store.files["softwareProducts-1.xml"]) != 4 {
		t.Fatalf("the full run must not skip files seeded by a trial run, got %+v", full)
	}
}

func TestSeederReportsFailedFileAndContinues(t *testing.T) {
	server, _ := newSitemapServer(t)
	store := &seedStore{}
	failing := &http.Client{
		Transport: failPath{base: server.Client().Transport, path: "/sitemap/softwareProducts-2.xml"},
	}

	report, err := catalog.NewSeeder(failing, store, catalog.SeederSettings{BaseURL: server.URL}).
		Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "softwareProducts-2.xml") {
		t.Fatalf("expected an error naming the failed file, got %v", err)
	}
	if report.Files != 2 || report.Inserted != 5 {
		t.Fatalf("the other files must still be seeded, got %+v", report)
	}
}

// failPath answers one path with a server error.
type failPath struct {
	base http.RoundTripper
	path string
}

func (f failPath) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Path == f.path {
		return &http.Response{
			StatusCode: http.StatusInternalServerError, Body: http.NoBody, Header: http.Header{}, Request: r,
		}, nil
	}

	return f.base.RoundTrip(r)
}

func TestSeederSkipsAddressesOnOtherHosts(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/https-sitemap.xml", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(
			[]byte(`<sitemapindex><sitemap><loc>/sitemap/softwareProducts-1.xml</loc></sitemap></sitemapindex>`),
		)
	})

	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	mux.HandleFunc("/sitemap/softwareProducts-1.xml", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(urlset(
			server.URL+"/kaspersky/ok-1/", "https://evil.example.com/kaspersky/bad-2/", server.URL+"/zoho/ok-3/",
		)))
	})

	store := &seedStore{}

	report, err := runSeeder(t, server, store, catalog.SeederSettings{SeedLimit: 2})
	if err != nil || report.Inserted != 2 {
		t.Fatalf("foreign hosts must be skipped and not count to the limit: %+v, %v", report, err)
	}

	for _, urls := range store.files {
		for _, u := range urls {
			if !strings.HasPrefix(u.URL, server.URL) {
				t.Errorf("queued a foreign address %s", u.URL)
			}
		}
	}
}

func TestSeederRestartDownloadsOnlyTheIndexAndKeepsTheQueue(t *testing.T) {
	server, requests := newSitemapServer(t)
	store := &seedStore{}

	if _, err := runSeeder(t, server, store, catalog.SeederSettings{}); err != nil {
		t.Fatal(err)
	}
	queued := store.queued()
	*requests = nil

	for restart := range 2 {
		report, err := runSeeder(t, server, store, catalog.SeederSettings{})
		if err != nil {
			t.Fatal(err)
		}
		if report.Inserted != 0 || report.Skipped != 3 || report.Files != 3 {
			t.Fatalf("restart %d: unexpected report %+v", restart, report)
		}
		if store.queued() != queued {
			t.Fatalf("restart %d changed the queue: %d, was %d", restart, store.queued(), queued)
		}
	}

	if got := strings.Join(*requests, ","); got != "/https-sitemap.xml,/https-sitemap.xml" {
		t.Fatalf("a restart must request only the sitemap index, got %v", *requests)
	}
}

func TestSeederDownloadsOnlyMissingFiles(t *testing.T) {
	server, requests := newSitemapServer(t)
	store := &seedStore{files: map[string][]entities.CatalogSeedURL{
		"softwareProducts-1.xml": {{URL: server.URL + "/kaspersky/kis-1/"}},
		"hardwareProducts.xml":   {{URL: server.URL + "/canon/c-6/"}},
	}}

	report, err := runSeeder(t, server, store, catalog.SeederSettings{})
	if err != nil {
		t.Fatal(err)
	}
	if report.Skipped != 2 || report.Inserted != 1 {
		t.Fatalf("unexpected report %+v", report)
	}
	if got, want := strings.Join(*requests, ","), "/https-sitemap.xml,/sitemap/softwareProducts-2.xml"; got != want {
		t.Fatalf("requested %s, want %s", got, want)
	}
}

func TestSeederTrialKeyDoesNotSkipTheFullRunButSkipsItself(t *testing.T) {
	server, requests := newSitemapServer(t)
	store := &seedStore{}

	if _, err := runSeeder(t, server, store, catalog.SeederSettings{SeedLimit: 2}); err != nil {
		t.Fatal(err)
	}
	*requests = nil

	again, err := runSeeder(t, server, store, catalog.SeederSettings{SeedLimit: 2})
	if err != nil || again.Skipped != 3 || len(*requests) != 1 {
		t.Fatalf("the same trial must be skipped without downloads: %+v, %v, %v", again, err, *requests)
	}

	full, err := runSeeder(t, server, store, catalog.SeederSettings{})
	if err != nil || full.Skipped != 0 || len(*requests) != 5 {
		t.Fatalf("the full run must download all files: %+v, %v, %v", full, err, *requests)
	}
}
