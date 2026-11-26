package catalog_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/xml"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jmoiron/sqlx"
	"github.com/stretchr/testify/require"

	_ "github.com/jackc/pgx/v5/stdlib" // Registers the pgx driver.

	"git.limits.run/ksg/ai_forge/backend/manager/catalog"
	"git.limits.run/ksg/ai_forge/backend/storage/cockroach"
)

// feedMemory is a FeedObjects that keeps every published object in memory.
type feedMemory struct{ objects map[string][]byte }

func (m *feedMemory) Put(_ context.Context, key string, body io.Reader, _ int64, _ string) error {
	data, err := io.ReadAll(body)
	if err != nil {
		return err //nolint:wrapcheck // Test fake.
	}

	if m.objects == nil {
		m.objects = map[string][]byte{}
	}

	m.objects[key] = data

	return nil
}

// feedCategory is the part of a <category> element the test compares between builds.
type feedCategory struct {
	ID     int    `xml:"id,attr"`
	Parent int    `xml:"parentId,attr"`
	Name   string `xml:",chardata"`
}

type feedDocument struct {
	Categories []feedCategory `xml:"shop>categories>category"`
	Offers     []struct {
		ID int64 `xml:"id,attr"`
	} `xml:"shop>offers>offer"`
}

func parseFeed(t *testing.T, data []byte) feedDocument {
	t.Helper()

	decoder := xml.NewDecoder(bytes.NewReader(data))

	var doc feedDocument
	require.NoError(t, decoder.Decode(&doc), "the feed must be well-formed XML")

	return doc
}

// testTree returns the test categories: the ids of the level-1 entries by name and the number of level-2 children.
func testTree(doc feedDocument, prefix string) (map[string]int, int) {
	top := map[string]int{}

	for _, category := range doc.Categories {
		if category.Parent == 0 && strings.HasPrefix(category.Name, prefix) {
			top[category.Name] = category.ID
		}
	}

	children := 0

	for _, category := range doc.Categories {
		for _, id := range top {
			if category.Parent == id {
				children++
			}
		}
	}

	return top, children
}

func TestFeedBuilderOnCockroach(t *testing.T) {
	dsn := os.Getenv("TEST_CRDB_DSN")
	if dsn == "" {
		t.Skip("set TEST_CRDB_DSN to an isolated, migrated CockroachDB database")
	}

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()

	db, err := sqlx.ConnectContext(ctx, "pgx", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	prefix := "feedtest-" + rand.Text() + "-"
	idBase := time.Now().UnixNano() % 1_000_000_000_000 // Far above the ids of the real catalog.

	urlPrefix := "https://feedtest.invalid/" + prefix

	cleanup := func() {
		background := context.Background()
		_, _ = db.ExecContext(background, "DELETE FROM catalog_products WHERE url LIKE $1", urlPrefix+"%")
		_, _ = db.ExecContext(background, "DELETE FROM catalog_categories WHERE category1 LIKE $1", prefix+"%")
	}

	t.Cleanup(cleanup)

	// Two priced products in different level-2 categories of one level-1 category, one without a price, one removed.
	for i, row := range []struct {
		price    *string
		removed  bool
		category string
		second   string
	}{
		{price: ptrString("1000"), category: prefix + "A", second: "one"},
		{price: ptrString("2500.50"), category: prefix + "A", second: "two"},
		{price: nil, category: prefix + "B", second: "one"},
		{price: ptrString("300"), removed: true, category: prefix + "C", second: "one"},
	} {
		var removed *time.Time
		if row.removed {
			now := time.Now()
			removed = &now
		}

		_, err = db.ExecContext(ctx, `
			INSERT INTO catalog_products (product_id, url, vendor_slug, vendor, sku, name, type, category1, category2,
				price, has_vat, vat_percent, removed_at)
			VALUES ($1, $2, 'feedtest', 'Feedtest', $3, $4, 'software', $5, $6, $7, true, 22, $8)
		`, idBase+int64(i), urlPrefix+string(rune('a'+i)), "SKU"+string(rune('A'+i)),
			"Feed test product "+string(rune('A'+i)), row.category, row.second, row.price, removed)
		require.NoError(t, err)
	}

	var wantOffers int
	require.NoError(t, db.GetContext(ctx, &wantOffers,
		"SELECT count(*) FROM catalog_products WHERE removed_at IS NULL AND price > 0"))
	require.GreaterOrEqual(t, wantOffers, 2)

	store := cockroach.New(slog.New(slog.DiscardHandler), db)

	build := func() (catalog.FeedResult, feedDocument) {
		objects := &feedMemory{}

		builder := catalog.NewFeedBuilder(store, objects, nil)

		result, buildErr := builder.Build(ctx, catalog.FeedOptions{PublishLatest: true})
		require.NoError(t, buildErr)
		require.True(t, result.Report.Checks.Passed, "self-check: %v", result.Report.Checks.Problems)

		data, ok := objects.objects[result.Key]
		require.True(t, ok, "the versioned feed must be published")
		require.Equal(t, data, objects.objects[result.LatestKey], "latest must be the same bytes")

		return result, parseFeed(t, data)
	}

	first, firstDoc := build()

	require.Equal(t, wantOffers, first.Report.Offers, "offers must match the products with a positive price")
	require.Len(t, firstDoc.Offers, wantOffers, "offer elements must match the report")
	require.Zero(t, first.Report.SkippedNoPrice+first.Report.SkippedBadPrice+first.Report.SkippedNoName+
		first.Report.SkippedNoVendor+first.Report.SkippedNoURL, "nothing priced may be skipped: %+v", first.Report)

	top, children := testTree(firstDoc, prefix)
	require.Len(t, top, 3, "A, B and C are in the catalog table and so in the category tree")
	require.Equal(t, 4, children, "A/one, A/two, B/one and C/one")

	_, secondDoc := build()

	secondTop, _ := testTree(secondDoc, prefix)
	require.Equal(t, top, secondTop, "category ids must not change between builds")
	require.Equal(t, firstDoc.Categories, secondDoc.Categories, "the whole category tree must be stable")
}

func ptrString(value string) *string { return &value }
