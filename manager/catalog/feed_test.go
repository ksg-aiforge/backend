package catalog

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

type fakeFeedStore struct {
	products   []entities.CatalogProduct
	categories map[[2]string]int64
	pages      int
}

func (f *fakeFeedStore) ProductsAfter(
	_ context.Context, afterID int64, limit int, includeUnpriced bool,
) ([]entities.CatalogProduct, error) {

	f.pages++

	var page []entities.CatalogProduct

	for i := range f.products {
		p := f.products[i]
		if p.ProductID <= afterID {
			continue
		}

		if !includeUnpriced && (p.Price == nil || *p.Price == "0") {
			continue
		}

		page = append(page, p)
	}

	sort.Slice(page, func(i, j int) bool { return page[i].ProductID < page[j].ProductID })

	if len(page) > limit {
		page = page[:limit]
	}

	return page, nil
}

func (f *fakeFeedStore) EnsureCategories(context.Context) (map[[2]string]int64, error) {
	return f.categories, nil
}

type putCall struct {
	key, contentType string
	body             []byte
}

type fakeFeedObjects struct{ calls []putCall }

func (f *fakeFeedObjects) Put(_ context.Context, key string, body io.Reader, size int64, contentType string) error {
	data, err := io.ReadAll(body)
	if err != nil {
		return err //nolint:wrapcheck // Test fake.
	}

	if int64(len(data)) != size {
		return errors.New("size mismatch") //nolint:err113 // Test fake.
	}

	f.calls = append(f.calls, putCall{key: key, contentType: contentType, body: data})

	return nil
}

func ptr[T any](v T) *T { return &v }

func testCategories() map[[2]string]int64 {
	return map[[2]string]int64{
		{"Безопасность", ""}:           2,
		{"Антивирусы", ""}:             1,
		{"Антивирусы", "Для сервера"}:  11,
		{"Безопасность", "Шифрование"}: 21,
		{"Антивирусы", "Для дома"}:     10,
	}
}

func goodProduct(id int64, sku string) entities.CatalogProduct {
	return entities.CatalogProduct{
		ProductID: id, URL: "https://store.softline.ru/p/" + sku, Vendor: "Kaspersky", SKU: sku,
		Name: "Антивирус " + sku, Category1: "Антивирусы", Category2: "Для дома", Price: ptr("39062"),
		HasVAT: ptr(true), Description: "Описание.", Images: []string{"https://img/1.jpg", "https://img/2.jpg"},
		Params: []entities.CatalogParam{{Name: "Тип лицензии", Value: "Новая"}, {Name: "Прочее", Value: "x"}},
	}
}

func newTestBuilder(store *fakeFeedStore, objects *fakeFeedObjects) *FeedBuilder {
	b := NewFeedBuilder(store, objects, nil)
	b.now = func() time.Time { return time.Date(2026, 11, 26, 21, 30, 5, 0, time.UTC) }

	return b
}

func buildFeed(t *testing.T, products []entities.CatalogProduct, opts FeedOptions) (FeedResult, *fakeFeedObjects) {
	t.Helper()

	objects := &fakeFeedObjects{}
	store := &fakeFeedStore{products: products, categories: testCategories()}

	result, err := newTestBuilder(store, objects).Build(context.Background(), opts)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}

	return result, objects
}

func feedBody(objects *fakeFeedObjects) string {
	return string(objects.calls[0].body)
}

func TestFeedStructureAndRequiredTags(t *testing.T) {
	result, objects := buildFeed(t, []entities.CatalogProduct{goodProduct(7, "KAV-1")}, FeedOptions{})
	body := feedBody(objects)

	for _, want := range []string{
		`<?xml version="1.0" encoding="UTF-8"?>`,
		`<yml_catalog date="2026-11-27 00:30">`,
		`<currency id="RUB" rate="1"/>`,
		`<offer id="7">`, `<name>Антивирус KAV-1</name>`, `<vendor>Kaspersky</vendor>`,
		`<vendorCode>KAV-1</vendorCode>`, `<units>шт</units>`, `<currencyId>RUB</currencyId>`,
		`<categoryId>10</categoryId>`, `<description>Описание.</description>`, `<price>39062</price>`,
		`<price_1>39062</price_1>`, `<price_11>39062</price_11>`, `<picture>https://img/1.jpg</picture>`,
		`<param id="1001" name="Тип лицензии">Новая</param>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("feed lacks %q:\n%s", want, body)
		}
	}

	if strings.Contains(body, "img/2.jpg") || strings.Contains(body, "Прочее") || strings.Contains(body, "<vat>") {
		t.Errorf("feed has a second picture, an unknown param or vat:\n%s", body)
	}

	if result.Report.Offers != 1 || !result.Report.Checks.Passed || result.Report.Categories != 5 {
		t.Errorf("report: %+v", result.Report)
	}
}

func TestFeedCategoryOrderAndParents(t *testing.T) {
	_, objects := buildFeed(t, []entities.CatalogProduct{goodProduct(1, "A")}, FeedOptions{})
	body := feedBody(objects)

	order := []string{
		`<category id="1">Антивирусы</category>`, `<category id="2">Безопасность</category>`,
		`<category id="10" parentId="1">Для дома</category>`, `<category id="11" parentId="1">Для сервера</category>`,
		`<category id="21" parentId="2">Шифрование</category>`,
	}

	last := -1

	for _, line := range order {
		at := strings.Index(body, line)
		if at < 0 || at < last {
			t.Fatalf("category %q is missing or out of order (at %d, previous %d)", line, at, last)
		}

		last = at
	}
}

func TestFeedCategoryFallbackToFirstLevel(t *testing.T) {
	p := goodProduct(1, "A")
	p.Category2 = ""

	_, objects := buildFeed(t, []entities.CatalogProduct{p}, FeedOptions{})

	if !strings.Contains(feedBody(objects), "<categoryId>1</categoryId>") {
		t.Errorf("product without category2 must go to the first-level category:\n%s", feedBody(objects))
	}
}

func TestFeedEscaping(t *testing.T) {
	p := goodProduct(1, "A&B")
	p.Name = "Лицензия <Pro> \"Max\" & 'Co'\x00\x07\x1b"
	p.Description = "Строка 1\x08\nСтрока 2 &amp; \ufffe"

	result, objects := buildFeed(t, []entities.CatalogProduct{p}, FeedOptions{})
	body := feedBody(objects)

	for _, want := range []string{
		"<vendorCode>A&amp;B</vendorCode>",
		"<name>Лицензия &lt;Pro&gt; &quot;Max&quot; &amp; &apos;Co&apos;</name>",
		"Строка 1\nСтрока 2 &amp;amp; </description>",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("feed lacks %q:\n%s", want, body)
		}
	}

	for _, bad := range []string{"\x00", "\x07", "\x1b", "\x08", "\ufffe"} {
		if strings.Contains(body, bad) {
			t.Errorf("feed has the control character %q", bad)
		}
	}

	if !result.Report.Checks.Passed {
		t.Errorf("checks: %+v", result.Report.Checks)
	}
}

func TestFeedEmptyVendorSkippedAndCounted(t *testing.T) {
	noVendor := goodProduct(2, "B")
	noVendor.Vendor = "  "

	result, objects := buildFeed(t, []entities.CatalogProduct{goodProduct(1, "A"), noVendor}, FeedOptions{})

	if strings.Contains(feedBody(objects), `<offer id="2">`) || result.Report.SkippedNoVendor != 1 ||
		result.Report.Offers != 1 {

		t.Errorf("vendorless product must be skipped and counted: %+v", result.Report)
	}
}

func TestFeedDuplicateVendorCodesKeptAndCounted(t *testing.T) {
	products := []entities.CatalogProduct{goodProduct(1, "SAME"), goodProduct(2, "SAME"), goodProduct(3, "OTHER")}

	result, objects := buildFeed(t, products, FeedOptions{})

	if strings.Count(feedBody(objects), "<offer id=") != 3 {
		t.Errorf("duplicates must stay in the feed")
	}

	if result.Report.DuplicateVendorCodes != 1 || result.Report.DuplicateVendorCodeOffers != 2 {
		t.Errorf("duplicates: %+v", result.Report)
	}
}

func TestFeedGeneratedDescription(t *testing.T) {
	p := goodProduct(1, "A")
	p.Description = "  "

	result, objects := buildFeed(t, []entities.CatalogProduct{p}, FeedOptions{})

	want := "<description>Антивирус A. Производитель: Kaspersky. Категория: Антивирусы &gt; Для дома.</description>"
	if !strings.Contains(feedBody(objects), want) || result.Report.OffersWithGeneratedDesc != 1 {
		t.Errorf("generated description missing:\n%s", feedBody(objects))
	}
}

func TestFeedUnpricedOption(t *testing.T) {
	unpriced := goodProduct(2, "B")
	unpriced.Price = nil
	zero := goodProduct(3, "C")
	zero.Price = ptr("0")
	products := []entities.CatalogProduct{goodProduct(1, "A"), unpriced, zero}

	result, objects := buildFeed(t, products, FeedOptions{})
	if result.Report.Offers != 1 || strings.Contains(feedBody(objects), `<offer id="2">`) {
		t.Errorf("default feed must hold only priced products: %+v", result.Report)
	}

	result, objects = buildFeed(t, products, FeedOptions{IncludeUnpriced: true})
	body := feedBody(objects)

	if result.Report.Offers != 3 || result.Report.OffersWithoutPrice != 2 || strings.Count(body, "<price>") != 1 {
		t.Errorf("unpriced feed: %+v\n%s", result.Report, body)
	}
}

func TestFeedLimitAndPaging(t *testing.T) {
	var products []entities.CatalogProduct
	for i := int64(1); i <= 7; i++ {
		products = append(products, goodProduct(i, "S"+string(rune('A'+i))))
	}

	objects := &fakeFeedObjects{}
	store := &fakeFeedStore{products: products, categories: testCategories()}

	result, err := newTestBuilder(store, objects).Build(context.Background(), FeedOptions{PageSize: 2, Limit: 5})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}

	if result.Report.Offers != 5 || result.Report.ProductsRead != 5 {
		t.Errorf("limit not applied: %+v", result.Report)
	}
}

func TestFeedPublishesFourKeysInOrder(t *testing.T) {
	result, objects := buildFeed(t, []entities.CatalogProduct{goodProduct(1, "A")}, FeedOptions{PublishLatest: true})

	wantKeys := []string{
		"catalog/feed/20261126T213005Z.xml", "catalog/feed/latest.xml", "catalog/feed/latest.sha256",
		"catalog/feed/20261126T213005Z.report.json",
	}

	if len(objects.calls) != 4 {
		t.Fatalf("puts: %d", len(objects.calls))
	}

	for i, key := range wantKeys {
		if objects.calls[i].key != key {
			t.Errorf("put %d: %s, want %s", i, objects.calls[i].key, key)
		}
	}

	if !bytes.Equal(objects.calls[0].body, objects.calls[1].body) || objects.calls[0].contentType != "application/xml" {
		t.Errorf("versioned and latest copies differ")
	}

	sum := sha256.Sum256(objects.calls[0].body)
	hexSum := hex.EncodeToString(sum[:])

	if string(objects.calls[2].body) != hexSum+"\n" || result.SHA256 != hexSum ||
		result.Size != int64(len(objects.calls[0].body)) {

		t.Errorf("checksum mismatch: %q vs %s", objects.calls[2].body, hexSum)
	}

	var report FeedReport
	if err := json.Unmarshal(
		objects.calls[3].body,
		&report,
	); err != nil || report.SHA256 != hexSum ||
		!report.Checks.Passed {

		t.Errorf("report: %v %+v", err, report)
	}

	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(hexSum) {
		t.Errorf("sha: %s", hexSum)
	}
}

func damaged(old, replacement string) func(io.Writer) io.Writer {
	return func(w io.Writer) io.Writer {
		return writerFunc(func(p []byte) (int, error) {
			if _, err := w.Write(bytes.ReplaceAll(p, []byte(old), []byte(replacement))); err != nil {
				return 0, err //nolint:wrapcheck // Test helper.
			}

			return len(p), nil
		})
	}
}

type writerFunc func(p []byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

func TestFeedSelfCheckCatchesBrokenFeedAndDoesNotPublish(t *testing.T) {
	cases := map[string]struct{ old, replacement, problem string }{
		"duplicate offer id": {`<offer id="2">`, `<offer id="1">`, "offer id 1 repeats"},
		"missing category":   {"<categoryId>10</categoryId>", "<categoryId>999</categoryId>", "missing category"},
		"missing parent":     {`parentId="1"`, `parentId="77"`, "missing parent 77"},
		"duplicate category": {`<category id="2">`, `<category id="1">`, "category id 1 repeats"},
		"bad param id":       {`<param id="1001"`, `<param id="abc"`, `param id "abc"`},
		"bad number":         {"<price_3>39062</price_3>", "<price_3>39 062 руб</price_3>", "price_3"},
		"bad date":           {`date="2026-11-27 00:30"`, `date="2026-11-27T00:30"`, "does not match"},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			objects := &fakeFeedObjects{}
			store := &fakeFeedStore{
				products:   []entities.CatalogProduct{goodProduct(1, "A"), goodProduct(2, "B")},
				categories: testCategories(),
			}
			builder := newTestBuilder(store, objects)
			builder.wrapWriter = damaged(tc.old, tc.replacement)

			_, err := builder.Build(context.Background(), FeedOptions{})
			if !errors.Is(err, ErrFeedSelfCheck) || !strings.Contains(err.Error(), tc.problem) {
				t.Fatalf("error %v, want self-check failure with %q", err, tc.problem)
			}

			if len(objects.calls) != 0 {
				t.Errorf("a broken feed was published: %d puts", len(objects.calls))
			}
		})
	}
}

func TestFeedSelfCheckCatchesEmptyAndInvalidXML(t *testing.T) {
	objects := &fakeFeedObjects{}
	store := &fakeFeedStore{categories: testCategories()}

	if _, err := newTestBuilder(
		store,
		objects,
	).Build(context.Background(), FeedOptions{}); !errors.Is(
		err,
		ErrFeedSelfCheck,
	) {

		t.Errorf("empty feed: %v", err)
	}

	store.products = []entities.CatalogProduct{goodProduct(1, "A")}
	builder := newTestBuilder(store, objects)
	builder.wrapWriter = damaged("<name>Антивирус A</name>", "<name>Антивирус \x01 A</name>")

	if _, err := builder.Build(context.Background(), FeedOptions{}); !errors.Is(err, ErrFeedSelfCheck) {
		t.Errorf("invalid character: %v", err)
	}

	if len(objects.calls) != 0 {
		t.Errorf("published %d objects", len(objects.calls))
	}
}

func TestFeedVATShare(t *testing.T) {
	noVAT := goodProduct(2, "B")
	noVAT.HasVAT = ptr(false)
	unknown := goodProduct(3, "C")
	unknown.HasVAT = nil

	result, _ := buildFeed(t, []entities.CatalogProduct{goodProduct(1, "A"), noVAT, unknown}, FeedOptions{})

	if result.Report.VATFalse != 1 || result.Report.VATUnknown != 1 || result.Report.VATFalseShare < 0.33 ||
		result.Report.VATFalseShare > 0.34 {

		t.Errorf("vat accounting: %+v", result.Report)
	}
}

func TestFeedLatestPublishing(t *testing.T) {
	products := []entities.CatalogProduct{goodProduct(1, "A"), goodProduct(2, "B")}
	cases := []struct {
		name string
		opts FeedOptions
		want bool
	}{
		{"default", FeedOptions{}, false},
		{"explicit", FeedOptions{PublishLatest: true}, true},
		{"limit", FeedOptions{PublishLatest: true, Limit: 1}, false},
		{"unpriced", FeedOptions{PublishLatest: true, IncludeUnpriced: true}, false},
	}

	for _, tc := range cases {
		result, objects := buildFeed(t, products, tc.opts)

		var got []string
		for _, call := range objects.calls {
			got = append(got, call.key)
		}

		hasLatest := strings.Contains(strings.Join(got, " "), "latest.")
		if hasLatest != tc.want || result.Report.PublishedLatest != tc.want || (result.LatestKey != "") != tc.want {
			t.Errorf("%s: keys %v, report %+v", tc.name, got, result.Report)
		}

		wantPuts := 2
		if tc.want {
			wantPuts = 4
		}

		if len(got) != wantPuts {
			t.Errorf("%s: %d puts, want %d: %v", tc.name, len(got), wantPuts, got)
		}
	}
}

func TestFeedMatchesCategoriesWithIrregularSpaces(t *testing.T) {
	categories := map[[2]string]int64{
		{"Антивирусы", ""}:          1,
		{"Антивирусы", "Для  дома"}: 10,
	}
	product := goodProduct(1, "A")
	product.Category2 = "Для\u00a0 дома"

	objects := &fakeFeedObjects{}
	store := &fakeFeedStore{products: []entities.CatalogProduct{product}, categories: categories}

	result, err := newTestBuilder(store, objects).Build(context.Background(), FeedOptions{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}

	body := feedBody(objects)
	if result.Report.SkippedNoCategory != 0 || !strings.Contains(body, "<categoryId>10</categoryId>") {
		t.Errorf("offer lost its second-level category: %+v\n%s", result.Report, body)
	}
}
