package cockroach

import (
	"context"
	"crypto/rand"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/manager/catalog"
	"git.limits.run/ksg/ai_forge/backend/storage"
)

// catalogTestPriority sorts the test work ahead of anything else that may sit in a shared test database.
const catalogTestPriority = -1_000_000

type catalogFixture struct {
	db     *Storage
	prefix string
}

func newCatalogFixture(t *testing.T) catalogFixture {
	t.Helper()

	fixture := catalogFixture{db: procurementTestStore(t), prefix: "https://test.invalid/" + rand.Text() + "/"}
	t.Cleanup(func() {
		ctx := context.Background()
		like := fixture.prefix + "%"
		_, _ = fixture.db.db.ExecContext(ctx, "DELETE FROM catalog_work WHERE url LIKE $1", like)
		_, _ = fixture.db.db.ExecContext(ctx, "DELETE FROM catalog_products WHERE url LIKE $1", like)
		_, _ = fixture.db.db.ExecContext(ctx, "DELETE FROM catalog_seed WHERE file LIKE $1", like)
		_, _ = fixture.db.db.ExecContext(
			ctx,
			"DELETE FROM catalog_categories WHERE category1 LIKE $1",
			fixture.prefix+"%",
		)
	})

	return fixture
}

func (f catalogFixture) urls(n, priority int) []entities.CatalogSeedURL {
	urls := make([]entities.CatalogSeedURL, 0, n)
	for i := range n {
		urls = append(urls, entities.CatalogSeedURL{URL: fmt.Sprintf("%s%05d", f.prefix, i), Priority: priority})
	}

	return urls
}

func (f catalogFixture) expireLease(t *testing.T, url string) {
	t.Helper()

	_, err := f.db.db.ExecContext(
		t.Context(), "UPDATE catalog_work SET lease_until = now() - '1s'::INTERVAL WHERE url = $1", url,
	)
	require.NoError(t, err)
}

func (f catalogFixture) workRows(t *testing.T) int {
	t.Helper()

	var count int
	require.NoError(t, f.db.db.GetContext(
		t.Context(), &count, "SELECT count(*) FROM catalog_work WHERE url LIKE $1", f.prefix+"%",
	))

	return count
}

func TestCatalogPendingIncludesFutureRetriesAndLeases(t *testing.T) {
	f := newCatalogFixture(t)
	ctx := t.Context()
	urls := f.urls(1, catalogTestPriority)
	_, _, err := f.db.SeedFile(ctx, f.prefix+"pending", urls, false)
	require.NoError(t, err)
	claims, err := f.db.Claim(ctx, 1, time.Minute)
	require.NoError(t, err)
	require.Len(t, claims, 1)
	require.Equal(t, urls[0].URL, claims[0].URL)
	requirePending := func(want bool) {
		t.Helper()
		pending, pendingErr := f.db.HasPending(ctx)
		require.NoError(t, pendingErr)
		require.Equal(t, want, pending)
	}
	requirePending(true)
	claimsWhileLeased, err := f.db.Claim(ctx, 1, time.Minute)
	require.NoError(t, err)
	require.Empty(t, claimsWhileLeased)

	future := time.Now().Add(time.Hour)
	require.NoError(t, f.db.Fail(ctx, claims[0], entities.CatalogFailure{Reason: "network", RetryAt: &future}))
	requirePending(true)
	claimsWhileDelayed, err := f.db.Claim(ctx, 1, time.Minute)
	require.NoError(t, err)
	require.Empty(t, claimsWhileDelayed)

	_, err = f.db.db.ExecContext(ctx, "UPDATE catalog_work SET retry_at = now() WHERE url = $1", urls[0].URL)
	require.NoError(t, err)
	claims, err = f.db.Claim(ctx, 1, time.Minute)
	require.NoError(t, err)
	require.Len(t, claims, 1)
	require.NoError(t, f.db.Fail(ctx, claims[0], entities.CatalogFailure{Reason: "redirected"}))
	requirePending(false)
}

type catalogFetcher func(context.Context, string) ([]byte, error)

func (f catalogFetcher) Fetch(ctx context.Context, url string) ([]byte, error) { return f(ctx, url) }

func TestCatalogCrawlOnceResumesExpiredLease(t *testing.T) {
	f := newCatalogFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	urls := f.urls(2, catalogTestPriority)
	_, _, err := f.db.SeedFile(ctx, f.prefix+"resume", urls, false)
	require.NoError(t, err)
	previous, err := f.db.Claim(ctx, 2, time.Minute)
	require.NoError(t, err)
	require.Len(t, previous, 2)
	require.NoError(t, f.db.Complete(ctx, previous[0], entities.CatalogProduct{
		ProductID: 9_000_000_070,
		URL:       previous[0].URL,
		Name:      "saved before interruption",
	}))
	f.expireLease(t, previous[1].URL)

	err = catalog.New(f.db, nil).CrawlOnce(ctx, catalog.CrawlSettings{
		Workers:  2,
		Batch:    1,
		IdleWait: 5 * time.Millisecond,
		SkipRaw:  true,
		Fetcher: catalogFetcher(func(_ context.Context, url string) ([]byte, error) {
			if url != previous[1].URL {
				return nil, fmt.Errorf("unexpected fetch of %s", url)
			}
			return []byte("saved after restart"), nil
		}),
		Parse: func(page []byte, url string) (entities.CatalogProduct, error) {
			return entities.CatalogProduct{ProductID: 9_000_000_071, URL: url, Name: string(page)}, nil
		},
	})
	require.NoError(t, err)
	require.Zero(t, f.workRows(t))
	var names []string
	err = f.db.db.SelectContext(ctx, &names,
		"SELECT name FROM catalog_products WHERE url LIKE $1 ORDER BY url", f.prefix+"%")
	require.NoError(t, err)
	require.Equal(t, []string{"saved before interruption", "saved after restart"}, names)
}

func TestCatalogClaimFollowsPriorityAndURL(t *testing.T) {
	f := newCatalogFixture(t)
	ctx := t.Context()
	low := f.urls(3, catalogTestPriority+1)
	high := []entities.CatalogSeedURL{
		{URL: f.prefix + "zzz", Priority: catalogTestPriority},
		{URL: f.prefix + "aaa", Priority: catalogTestPriority},
	}
	_, _, err := f.db.SeedFile(ctx, f.prefix+"claim", append(low, high...), false)
	require.NoError(t, err)

	claims, err := f.db.Claim(ctx, 4, time.Minute)
	require.NoError(t, err)
	require.Len(t, claims, 4)
	got := make([]string, 0, len(claims))
	for _, claim := range claims {
		got = append(got, claim.URL)
		require.Equal(t, 1, claim.Attempt)
		require.Equal(t, claims[0].Token, claim.Token)
	}
	require.ElementsMatch(t, []string{f.prefix + "aaa", f.prefix + "zzz", low[0].URL, low[1].URL}, got)
	require.Equal(t, catalogTestPriority, claims[0].Priority)
	require.Equal(t, catalogTestPriority, claims[1].Priority)
	require.Equal(t, catalogTestPriority+1, claims[3].Priority)

	again, err := f.db.Claim(ctx, 10, time.Minute)
	require.NoError(t, err)
	require.Len(t, again, 1, "leased rows must not be claimed twice")
	require.Equal(t, low[2].URL, again[0].URL)
}

func TestCatalogConcurrentClaimsDoNotOverlap(t *testing.T) {
	f := newCatalogFixture(t)
	ctx := t.Context()
	_, _, err := f.db.SeedFile(ctx, f.prefix+"concurrent", f.urls(60, catalogTestPriority), false)
	require.NoError(t, err)

	var mutex sync.Mutex
	seen := make(map[string]int)
	var group sync.WaitGroup
	for range 6 {
		group.Go(func() {
			claims, claimErr := f.db.Claim(ctx, 10, time.Minute)
			require.NoError(t, claimErr)
			mutex.Lock()
			defer mutex.Unlock()
			for _, claim := range claims {
				seen[claim.URL]++
			}
		})
	}
	group.Wait()

	for url, count := range seen {
		require.Equal(t, 1, count, url)
	}
	require.Len(t, seen, 60)
}

func TestCatalogStaleClaimCannotCompleteOrFail(t *testing.T) {
	f := newCatalogFixture(t)
	ctx := t.Context()
	_, _, err := f.db.SeedFile(ctx, f.prefix+"stale", f.urls(1, catalogTestPriority), false)
	require.NoError(t, err)

	claims, err := f.db.Claim(ctx, 1, time.Minute)
	require.NoError(t, err)
	stale := claims[0]
	f.expireLease(t, stale.URL)

	claims, err = f.db.Claim(ctx, 1, time.Minute)
	require.NoError(t, err)
	require.Len(t, claims, 1)
	fresh := claims[0]
	require.NotEqual(t, stale.Token, fresh.Token)
	require.Equal(t, 2, fresh.Attempt)

	product := entities.CatalogProduct{ProductID: 9_000_000_001, URL: stale.URL, Name: "stale"}
	require.ErrorIs(t, f.db.Complete(ctx, stale, product), storage.ErrStaleLease)
	require.ErrorIs(t, f.db.Fail(ctx, stale, entities.CatalogFailure{Reason: "late"}), storage.ErrStaleLease)
	require.Equal(t, 1, f.workRows(t))
	products, err := f.db.ProductsAfter(ctx, 9_000_000_000, 10, true)
	require.NoError(t, err)
	require.Empty(t, products, "a stale completion must not store the product")

	product.ProductID = 9_000_000_002
	require.NoError(t, f.db.Complete(ctx, fresh, product))
	require.Zero(t, f.workRows(t))
}

func TestCatalogFailRetriesAndGivesUp(t *testing.T) {
	f := newCatalogFixture(t)
	ctx := t.Context()
	_, _, err := f.db.SeedFile(ctx, f.prefix+"fail", f.urls(1, catalogTestPriority), false)
	require.NoError(t, err)

	claims, err := f.db.Claim(ctx, 1, time.Minute)
	require.NoError(t, err)
	url := claims[0].URL
	later := time.Now().Add(time.Hour)
	require.NoError(t, f.db.Fail(ctx, claims[0], entities.CatalogFailure{Reason: "http_503", RetryAt: &later}))

	claims, err = f.db.Claim(ctx, 5, time.Minute)
	require.NoError(t, err)
	require.Empty(t, claims, "a backed-off row is not due")

	_, err = f.db.db.ExecContext(ctx, "UPDATE catalog_work SET retry_at = now() - '1s'::INTERVAL WHERE url = $1", url)
	require.NoError(t, err)
	claims, err = f.db.Claim(ctx, 1, time.Minute)
	require.NoError(t, err)
	require.Len(t, claims, 1)
	require.Equal(t, 2, claims[0].Attempt)

	require.NoError(t, f.db.Fail(ctx, claims[0], entities.CatalogFailure{Reason: "parse_error"}))
	claims, err = f.db.Claim(ctx, 5, time.Minute)
	require.NoError(t, err)
	require.Empty(t, claims, "a final refusal leaves the queue")
	require.Equal(t, 1, f.workRows(t))

	counters, err := f.db.Counters(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 1, counters.GaveUp[catalogTestPriority])
	require.EqualValues(t, 0, counters.Queued[catalogTestPriority])
	require.GreaterOrEqual(t, counters.Errors["parse_error"], int64(1))
}

func TestCatalogSeedIsIdempotentAndForceReseeds(t *testing.T) {
	f := newCatalogFixture(t)
	ctx := t.Context()
	file := f.prefix + "seed"
	urls := f.urls(4500, catalogTestPriority+5)
	urls = append(urls, urls[0]) // A duplicate inside the file must not break the batch.

	inserted, already, err := f.db.SeedFile(ctx, file, urls, false)
	require.NoError(t, err)
	require.False(t, already)
	require.Equal(t, 4500, inserted)
	require.Equal(t, 4500, f.workRows(t))

	inserted, already, err = f.db.SeedFile(ctx, file, urls, false)
	require.NoError(t, err)
	require.True(t, already)
	require.Zero(t, inserted)

	claims, err := f.db.Claim(ctx, 1, time.Minute)
	require.NoError(t, err)
	require.NoError(t, f.db.Complete(ctx, claims[0], entities.CatalogProduct{
		ProductID: 9_000_000_010, URL: claims[0].URL, Name: "done",
	}))

	more := append(f.urls(4500, catalogTestPriority+5), entities.CatalogSeedURL{URL: f.prefix + "extra", Priority: 1})
	inserted, already, err = f.db.SeedFile(ctx, file, more, true)
	require.NoError(t, err)
	require.False(t, already)
	require.Equal(t, 1, inserted, "force keeps existing work and skips URLs that are already products")
	require.Equal(t, 4500, f.workRows(t))

	var urlCount int
	require.NoError(t, f.db.db.GetContext(ctx, &urlCount, "SELECT urls FROM catalog_seed WHERE file = $1", file))
	require.Equal(t, 4501, urlCount)
}

func TestCatalogCompleteUpsertsProductAndRemovedAt(t *testing.T) {
	f := newCatalogFixture(t)
	ctx := t.Context()
	urls := f.urls(1, catalogTestPriority)
	_, _, err := f.db.SeedFile(ctx, f.prefix+"upsert", urls, false)
	require.NoError(t, err)
	claims, err := f.db.Claim(ctx, 1, time.Minute)
	require.NoError(t, err)

	price, vat, percent := "80192.06", true, 22
	product := entities.CatalogProduct{
		ProductID: 9_000_000_020, URL: urls[0].URL, VendorSlug: "vendor", Vendor: "Vendor", SKU: "SKU-1", Name: "Name",
		Type: "software", Category1: f.prefix + "Cat", Category2: "Sub", Price: &price, HasVAT: &vat,
		VATPercent: &percent, MinQuantity: 3, Description: "text",
		Params: []entities.CatalogParam{{Name: "b", Value: "2"}, {Name: "a", Value: "1"}},
		Images: []string{"https://img/1.jpg"},
		RawKey: "sha256/abc", ParserVersion: 2, FetchedAt: time.Now().UTC().Truncate(time.Microsecond),
	}
	require.NoError(t, f.db.Complete(ctx, claims[0], product))
	require.Zero(t, f.workRows(t))

	got, err := f.db.ProductsAfter(ctx, product.ProductID-1, 1, false)
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, product, got[0])

	removedAt := time.Now().UTC().Truncate(time.Microsecond)
	f.requeue(t, urls[0].URL)
	claims, err = f.db.Claim(ctx, 1, time.Minute)
	require.NoError(t, err)
	require.NoError(t, f.db.Complete(ctx, claims[0], entities.CatalogProduct{
		ProductID: product.ProductID, URL: urls[0].URL, RemovedAt: &removedAt,
	}))
	got, err = f.db.ProductsAfter(ctx, product.ProductID-1, 1, true)
	require.NoError(t, err)
	require.Empty(t, got, "removed products are not listed")

	var stored struct {
		Name      string     `db:"name"`
		RemovedAt *time.Time `db:"removed_at"`
	}
	require.NoError(t, f.db.db.GetContext(ctx, &stored,
		"SELECT name, removed_at FROM catalog_products WHERE product_id = $1", product.ProductID))
	require.Equal(t, "Name", stored.Name, "removal keeps the stored fields")
	require.NotNil(t, stored.RemovedAt)

	f.requeue(t, urls[0].URL)
	claims, err = f.db.Claim(ctx, 1, time.Minute)
	require.NoError(t, err)
	product.Name = "Renamed"
	require.NoError(t, f.db.Complete(ctx, claims[0], product))
	got, err = f.db.ProductsAfter(ctx, product.ProductID-1, 1, false)
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, "Renamed", got[0].Name)
	require.Nil(t, got[0].RemovedAt, "a live page clears removed_at")
}

func (f catalogFixture) requeue(t *testing.T, url string) {
	t.Helper()

	_, err := f.db.db.ExecContext(t.Context(),
		"INSERT INTO catalog_work (url, priority) VALUES ($1, $2) ON CONFLICT (url) DO NOTHING",
		url, catalogTestPriority)
	require.NoError(t, err)
}

func TestCatalogRemovedUnknownProductCreatesRow(t *testing.T) {
	f := newCatalogFixture(t)
	ctx := t.Context()
	urls := f.urls(1, catalogTestPriority)
	_, _, err := f.db.SeedFile(ctx, f.prefix+"gone", urls, false)
	require.NoError(t, err)
	claims, err := f.db.Claim(ctx, 1, time.Minute)
	require.NoError(t, err)

	removedAt := time.Now().UTC()
	require.NoError(t, f.db.Complete(ctx, claims[0], entities.CatalogProduct{
		ProductID: 9_000_000_030, RemovedAt: &removedAt,
	}))

	inserted, _, err := f.db.SeedFile(ctx, f.prefix+"gone-again", urls, false)
	require.NoError(t, err)
	require.Zero(t, inserted, "a stored product is not queued again")

	counters, err := f.db.Counters(ctx)
	require.NoError(t, err)
	require.GreaterOrEqual(t, counters.Removed, int64(1))
	require.GreaterOrEqual(t, counters.Products, int64(1))
	require.NotNil(t, counters.LastFetchedAt)
}

func TestCatalogProductsAfterFiltersUnpriced(t *testing.T) {
	f := newCatalogFixture(t)
	ctx := t.Context()
	urls := f.urls(2, catalogTestPriority)
	_, _, err := f.db.SeedFile(ctx, f.prefix+"priced", urls, false)
	require.NoError(t, err)
	claims, err := f.db.Claim(ctx, 2, time.Minute)
	require.NoError(t, err)

	price, zero := "100", "0"
	require.NoError(t, f.db.Complete(ctx, claims[0], entities.CatalogProduct{
		ProductID: 9_000_000_041, URL: claims[0].URL, Price: &price,
	}))
	require.NoError(
		t,
		f.db.Complete(ctx, claims[1], entities.CatalogProduct{ProductID: 9_000_000_042, URL: claims[1].URL}),
	)
	f.requeue(t, f.prefix+"zero")
	claims, err = f.db.Claim(ctx, 1, time.Minute)
	require.NoError(t, err)
	require.NoError(t, f.db.Complete(ctx, claims[0], entities.CatalogProduct{
		ProductID: 9_000_000_043, URL: claims[0].URL, Price: &zero,
	}))

	priced, err := f.db.ProductsAfter(ctx, 9_000_000_040, 10, false)
	require.NoError(t, err)
	require.Len(t, priced, 1)
	require.EqualValues(t, 9_000_000_041, priced[0].ProductID)
	require.Equal(t, "100", *priced[0].Price)

	all, err := f.db.ProductsAfter(ctx, 9_000_000_040, 2, true)
	require.NoError(t, err)
	require.Len(t, all, 2)
	require.Nil(t, all[1].Price)
	require.Empty(t, all[1].Params)
}

func TestCatalogEnsureCategoriesAreStable(t *testing.T) {
	f := newCatalogFixture(t)
	ctx := t.Context()
	urls := f.urls(3, catalogTestPriority)
	_, _, err := f.db.SeedFile(ctx, f.prefix+"categories", urls, false)
	require.NoError(t, err)
	claims, err := f.db.Claim(ctx, 3, time.Minute)
	require.NoError(t, err)
	first, second := f.prefix+"First", f.prefix+"Second"
	for i, pair := range [][2]string{{first, "A"}, {first, "B"}, {second, ""}} {
		require.NoError(t, f.db.Complete(ctx, claims[i], entities.CatalogProduct{
			ProductID: int64(9_000_000_050 + i), URL: claims[i].URL, Category1: pair[0], Category2: pair[1],
		}))
	}

	ids, err := f.db.EnsureCategories(ctx)
	require.NoError(t, err)
	mine := make(map[[2]string]int64)
	for pair, id := range ids {
		if len(pair[0]) >= len(f.prefix) && pair[0][:len(f.prefix)] == f.prefix {
			mine[pair] = id
		}
	}
	require.Len(t, mine, 4, "two subcategories and two first-level nodes")
	distinct := make(map[int64]bool)
	for _, id := range mine {
		require.Positive(t, id)
		distinct[id] = true
	}
	require.Len(t, distinct, 4)

	price := "1"
	f.requeue(t, f.prefix+"later")
	claims, err = f.db.Claim(ctx, 1, time.Minute)
	require.NoError(t, err)
	require.NoError(t, f.db.Complete(ctx, claims[0], entities.CatalogProduct{
		ProductID: 9_000_000_060, URL: claims[0].URL, Category1: first, Category2: "C", Price: &price,
	}))
	again, err := f.db.EnsureCategories(ctx)
	require.NoError(t, err)
	for pair, id := range mine {
		require.Equal(t, id, again[pair], pair)
	}
	require.Contains(t, again, [2]string{first, "C"})
	require.NotContains(t, distinct, again[[2]string{first, "C"}])
}

func TestCatalogSeededFilesListsPlainAndTrialKeys(t *testing.T) {
	f := newCatalogFixture(t)
	ctx := t.Context()
	plain, trial := f.prefix+"plain.xml", f.prefix+"trial.xml#limit=5"

	before, err := f.db.SeededFiles(ctx)
	require.NoError(t, err)
	require.NotContains(t, before, plain)

	_, _, err = f.db.SeedFile(ctx, plain, f.urls(2, catalogTestPriority), false)
	require.NoError(t, err)
	_, _, err = f.db.SeedFile(ctx, trial, f.urls(1, catalogTestPriority), false)
	require.NoError(t, err)

	after, err := f.db.SeededFiles(ctx)
	require.NoError(t, err)
	require.Contains(t, after, plain)
	require.Contains(t, after, trial)
	require.NotContains(t, after, f.prefix+"trial.xml", "a trial key must not count as the plain file")
}
