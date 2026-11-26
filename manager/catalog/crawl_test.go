package catalog_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/manager/catalog"
	catalogsvc "git.limits.run/ksg/ai_forge/backend/service/catalog"
	"git.limits.run/ksg/ai_forge/backend/storage"
)

const (
	zohoPath    = "/zoho/87026-6n-251900/"
	zohoPage    = "zoho_87026-6n-251900.html.gz"
	testTimeout = 5 * time.Second
)

func fixedNow() time.Time { return time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC) }

type workItem struct {
	attempts int
	retryAt  *time.Time
	gaveUp   bool
	leased   bool
	token    string
}

// fakeStore is an in-memory storage.Catalog that implements the queue part used by the crawler.
type fakeStore struct {
	storage.Catalog

	mu         sync.Mutex
	items      map[string]*workItem
	products   map[int64]entities.CatalogProduct
	failures   map[string]entities.CatalogFailure
	staleOnEnd bool
	tokens     int
}

func newFakeStore(urls ...string) *fakeStore {
	store := &fakeStore{
		items:    map[string]*workItem{},
		products: map[int64]entities.CatalogProduct{},
		failures: map[string]entities.CatalogFailure{},
	}
	for _, u := range urls {
		store.items[u] = &workItem{}
	}

	return store
}

func (s *fakeStore) Claim(_ context.Context, limit int, _ time.Duration) ([]entities.CatalogClaim, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var claims []entities.CatalogClaim
	for u, item := range s.items {
		if len(claims) == limit {
			break
		}
		if item.gaveUp || item.leased || (item.retryAt != nil && item.retryAt.After(fixedNow())) {
			continue
		}

		s.tokens++
		item.leased, item.attempts, item.token = true, item.attempts+1, fmt.Sprint("token-", s.tokens)
		claims = append(claims, entities.CatalogClaim{URL: u, Token: item.token, Attempt: item.attempts})
	}

	return claims, nil
}

func (s *fakeStore) Complete(_ context.Context, claim entities.CatalogClaim, product entities.CatalogProduct) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.staleOnEnd {
		return storage.ErrStaleLease
	}
	s.products[product.ProductID] = product
	delete(s.items, claim.URL)

	return nil
}

func (s *fakeStore) Fail(_ context.Context, claim entities.CatalogClaim, failure entities.CatalogFailure) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.staleOnEnd {
		return storage.ErrStaleLease
	}
	item := s.items[claim.URL]
	item.leased, item.retryAt, item.gaveUp = false, failure.RetryAt, failure.RetryAt == nil
	s.failures[claim.URL] = failure

	return nil
}

func (s *fakeStore) failure(u string) (entities.CatalogFailure, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	failure, ok := s.failures[u]

	return failure, ok
}

func (s *fakeStore) product(id int64) (entities.CatalogProduct, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	product, ok := s.products[id]

	return product, ok
}

type fakeObjects struct {
	mu   sync.Mutex
	data map[string][]byte
	err  error
}

func (o *fakeObjects) Store(_ context.Context, data []byte, mediaType string) (entities.ProcurementObject, error) {
	o.mu.Lock()
	defer o.mu.Unlock()

	if o.err != nil {
		return entities.ProcurementObject{}, o.err
	}
	if o.data == nil {
		o.data = map[string][]byte{}
	}
	key := fmt.Sprint("sha256/", len(o.data))
	o.data[key] = append([]byte(nil), data...)

	return entities.ProcurementObject{Key: key, MediaType: mediaType, Size: int64(len(data))}, nil
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.String()
}

func fixturePage(t *testing.T, name string) []byte {
	t.Helper()

	file, err := os.Open(filepath.Join("..", "..", "service", "catalog", "parser", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()

	reader, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	page, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}

	return page
}

type harness struct {
	t       *testing.T
	store   *fakeStore
	objects *fakeObjects
	server  *httptest.Server
	log     *syncBuffer
}

func newHarness(t *testing.T, handler http.HandlerFunc, urls ...string) *harness {
	t.Helper()

	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	for i, u := range urls {
		urls[i] = server.URL + u
	}

	return &harness{t: t, store: newFakeStore(urls...), objects: &fakeObjects{}, server: server, log: &syncBuffer{}}
}

// run crawls until done reports true (or the time is out), then stops the crawler and checks it returns nil.
func (h *harness) run(settings catalog.CrawlSettings, done func() bool) {
	h.t.Helper()

	settings.Fetcher = catalogsvc.NewFetcher(h.server.Client(), "catalog-test")
	settings.Logger = slog.New(slog.NewTextHandler(h.log, nil))
	settings.Now = fixedNow
	if settings.IdleWait == 0 {
		settings.IdleWait = 5 * time.Millisecond
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	result := make(chan error, 1)
	go func() { result <- catalog.New(h.store, h.objects).Crawl(ctx, settings) }()

	deadline := time.Now().Add(testTimeout)
	for !done() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !done() {
		h.t.Error("crawl did not reach the expected state in time")
	}

	cancel()
	select {
	case err := <-result:
		if err != nil {
			h.t.Errorf("Crawl returned %v, want nil after cancellation", err)
		}
	case <-time.After(testTimeout):
		h.t.Fatal("Crawl did not return after cancellation")
	}
}

func servePage(page []byte) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(page)
	}
}

func TestCrawlStoresProductAndRawPage(t *testing.T) {
	page := fixturePage(t, zohoPage)
	h := newHarness(t, servePage(page), zohoPath)

	h.run(catalog.CrawlSettings{Workers: 2}, func() bool { _, ok := h.store.product(251900); return ok })

	product, _ := h.store.product(251900)
	if product.SKU != "87026.6N" || product.RemovedAt != nil || !product.FetchedAt.Equal(fixedNow()) {
		t.Fatalf("unexpected product %+v", product)
	}
	packed, ok := h.objects.data[product.RawKey]
	if !ok {
		t.Fatalf("raw object %q was not stored", product.RawKey)
	}
	reader, err := gzip.NewReader(bytes.NewReader(packed))
	if err != nil {
		t.Fatal(err)
	}
	unpacked, _ := io.ReadAll(reader)
	if !bytes.Equal(unpacked, page) {
		t.Fatal("stored raw object is not the gzip of the served page")
	}
	if len(h.store.items) != 0 {
		t.Fatalf("work item must be gone, left %d", len(h.store.items))
	}
}

func TestCrawlSkipsRawPageWhenAsked(t *testing.T) {
	page := fixturePage(t, "cactus_cs-cli521c-m-y-96189.html.gz")
	h := newHarness(t, servePage(page), "/cactus/cs-cli521c-m-y-96189/")

	h.run(catalog.CrawlSettings{Workers: 1, SkipRaw: true}, func() bool { _, ok := h.store.product(96189); return ok })

	product, _ := h.store.product(96189)
	if product.RawKey != "" || len(h.objects.data) != 0 {
		t.Fatalf("raw page must not be stored, got key %q and %d objects", product.RawKey, len(h.objects.data))
	}
}

func TestCrawlMarksGonePageRemoved(t *testing.T) {
	h := newHarness(
		t,
		func(w http.ResponseWriter, _ *http.Request) { http.NotFound(w, nil) },
		"/vendor/some-card-424242/",
	)

	h.run(catalog.CrawlSettings{Workers: 1}, func() bool { _, ok := h.store.product(424242); return ok })

	product, _ := h.store.product(424242)
	if product.RemovedAt == nil || !strings.HasSuffix(product.URL, "/vendor/some-card-424242/") {
		t.Fatalf("unexpected removed product %+v", product)
	}
}

func TestCrawlRetriesAfterTooManyRequests(t *testing.T) {
	h := newHarness(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "7200")
		w.WriteHeader(http.StatusTooManyRequests)
	}, zohoPath)
	address := h.server.URL + zohoPath

	h.run(catalog.CrawlSettings{Workers: 1}, func() bool { _, ok := h.store.failure(address); return ok })

	failure, _ := h.store.failure(address)
	if failure.Reason != "http_429" || failure.RetryAt == nil || !failure.RetryAt.Equal(fixedNow().Add(2*time.Hour)) {
		t.Fatalf("Retry-After must win over the 1 minute backoff, got %+v", failure)
	}
}

func TestCrawlBackoffAndForbidden(t *testing.T) {
	for name, tc := range map[string]struct {
		status   int
		attempts int
		reason   string
		wait     time.Duration // Zero means a final refusal.
	}{
		"5xx first attempt":  {http.StatusBadGateway, 0, "http_502", time.Minute},
		"5xx third attempt":  {http.StatusBadGateway, 2, "http_502", 4 * time.Minute},
		"5xx capped":         {http.StatusBadGateway, 20, "http_502", 64 * time.Minute},
		"403 first attempt":  {http.StatusForbidden, 0, "http_403", time.Minute},
		"403 second attempt": {http.StatusForbidden, 1, "http_403", 2 * time.Minute},
		"403 fourth attempt": {http.StatusForbidden, 3, "http_403", 0},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(tc.status) }, zohoPath)
			address := h.server.URL + zohoPath
			h.store.items[address].attempts = tc.attempts

			h.run(catalog.CrawlSettings{Workers: 1}, func() bool { _, ok := h.store.failure(address); return ok })

			failure, _ := h.store.failure(address)
			if failure.Reason != tc.reason {
				t.Fatalf("reason %q, want %q", failure.Reason, tc.reason)
			}
			switch {
			case tc.wait == 0 && failure.RetryAt != nil:
				t.Fatalf("expected a final refusal, got retry at %v", failure.RetryAt)
			case tc.wait > 0 && (failure.RetryAt == nil || !failure.RetryAt.Equal(fixedNow().Add(tc.wait))):
				t.Fatalf("retry at %v, want %v", failure.RetryAt, fixedNow().Add(tc.wait))
			}
		})
	}
}

func TestCrawlUnparsablePagesAreFinalRefusals(t *testing.T) {
	pages := map[string]struct{ body, reason string }{
		"/a/card-1/": {`<html><body><h1 class="b-product-head__name">Name</h1></body></html>`, "parse_error"},
		"/b/card-2/": {`<html><body>Page moved</body></html>`, "not_product"},
	}
	h := newHarness(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(pages[r.URL.Path].body))
	}, "/a/card-1/", "/b/card-2/")

	h.run(catalog.CrawlSettings{Workers: 2}, func() bool {
		_, a := h.store.failure(h.server.URL + "/a/card-1/")
		_, b := h.store.failure(h.server.URL + "/b/card-2/")

		return a && b
	})

	for path, want := range pages {
		failure, _ := h.store.failure(h.server.URL + path)
		if failure.Reason != want.reason || failure.RetryAt != nil {
			t.Errorf("%s: got %+v, want final %s", path, failure, want.reason)
		}
	}
}

func TestCrawlRedirectedPageIsFinalRefusal(t *testing.T) {
	h := newHarness(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/family/" {
			_, _ = w.Write([]byte("<html><body>family page</body></html>"))

			return
		}
		http.Redirect(w, r, "/family/?redirect=1", http.StatusMovedPermanently)
	}, "/vendor/card-777/")

	u := "/vendor/card-777/"
	h.run(catalog.CrawlSettings{Workers: 1}, func() bool { _, ok := h.store.failure(h.server.URL + u); return ok })

	failure, _ := h.store.failure(h.server.URL + u)
	if failure.Reason != "redirected" || failure.RetryAt != nil {
		t.Fatalf("got %+v, want final redirected", failure)
	}
	if len(h.store.products) != 0 {
		t.Fatalf("a redirected page must not produce a product: %+v", h.store.products)
	}
	if !strings.Contains(h.log.String(), h.server.URL+"/family/?redirect=1") {
		t.Fatalf("log lacks the final address: %s", h.log.String())
	}
}

func TestCrawlStorageErrorIsRetriedWithoutProduct(t *testing.T) {
	h := newHarness(t, servePage(fixturePage(t, zohoPage)), zohoPath)
	h.objects.err = errors.New("s3 down")
	address := h.server.URL + zohoPath

	h.run(catalog.CrawlSettings{Workers: 1}, func() bool { _, ok := h.store.failure(address); return ok })

	failure, _ := h.store.failure(address)
	if failure.Reason != "storage_error" || failure.RetryAt == nil {
		t.Fatalf("unexpected failure %+v", failure)
	}
	if _, ok := h.store.product(251900); ok {
		t.Fatal("product must not be saved when the raw page was not stored")
	}
}

func TestCrawlPausesWhenTooManyRequestsFail(t *testing.T) {
	var (
		mu    sync.Mutex
		times []time.Time
	)
	urls := make([]string, 40)
	for i := range urls {
		urls[i] = fmt.Sprintf("/v/card-%d/", i+1)
	}
	h := newHarness(t, func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		times = append(times, time.Now())
		mu.Unlock()
		w.WriteHeader(http.StatusInternalServerError)
	}, urls...)

	pause := 300 * time.Millisecond
	h.run(catalog.CrawlSettings{Workers: 2, Batch: 1, FailureWindow: 10, MaxFailureRatio: 0.5, Pause: pause},
		func() bool {
			mu.Lock()
			defer mu.Unlock()

			// The fake store never expires claims left behind by a paused worker.
			return len(times) >= 20
		})

	if !strings.Contains(h.log.String(), "crawler paused") {
		t.Fatalf("pause was not logged:\n%s", h.log.String())
	}
	mu.Lock()
	defer mu.Unlock()
	var longest time.Duration
	for i := 1; i < len(times); i++ {
		longest = max(longest, times[i].Sub(times[i-1]))
	}
	if longest < pause*8/10 {
		t.Fatalf("longest gap between requests is %v, want about the %v pause", longest, pause)
	}
}

func TestCrawlDoesNotPauseOnMissingPages(t *testing.T) {
	urls := make([]string, 30)
	for i := range urls {
		urls[i] = fmt.Sprintf("/v/card-%d/", i+1)
	}
	h := newHarness(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotFound) }, urls...)

	h.run(catalog.CrawlSettings{Workers: 2, FailureWindow: 10, Pause: time.Hour}, func() bool {
		h.store.mu.Lock()
		defer h.store.mu.Unlock()

		return len(h.store.products) == 30
	})

	if strings.Contains(h.log.String(), "paused") {
		t.Fatal("404 answers must not count as failures")
	}
}

func TestCrawlIgnoresStaleLease(t *testing.T) {
	var requests atomic.Int32
	page := servePage(fixturePage(t, zohoPage))
	h := newHarness(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		page(w, r)
	}, zohoPath)
	h.store.staleOnEnd = true

	h.run(catalog.CrawlSettings{Workers: 1}, func() bool { return requests.Load() > 0 })
	time.Sleep(20 * time.Millisecond)

	if strings.Contains(h.log.String(), "level=WARN") {
		t.Fatalf("a stale lease must be skipped silently:\n%s", h.log.String())
	}
}
