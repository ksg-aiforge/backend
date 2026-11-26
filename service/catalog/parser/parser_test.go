package parser_test

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/catalog/parser"
)

type expectedParam struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type expectedProduct struct {
	File             string          `json:"file"`
	URL              string          `json:"url"`
	ProductID        int64           `json:"productId"`
	VendorSlug       string          `json:"vendorSlug"`
	Vendor           string          `json:"vendor"`
	SKU              string          `json:"sku"`
	Name             string          `json:"name"`
	Type             string          `json:"type"`
	Category1        string          `json:"category1"`
	Category2        string          `json:"category2"`
	Price            *string         `json:"price"`
	HasVAT           *bool           `json:"hasVat"`
	VATPercent       *int            `json:"vatPercent"`
	MinQuantity      int             `json:"minQuantity"`
	DescriptionStart string          `json:"descriptionPrefix"`
	Params           []expectedParam `json:"params"`
	Images           []string        `json:"images"`
}

func readFixture(t *testing.T, name string) []byte {
	t.Helper()

	file, err := os.Open(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("opening fixture: %v", err)
	}

	defer func() { _ = file.Close() }()

	reader, err := gzip.NewReader(file)
	if err != nil {
		t.Fatalf("unpacking fixture %s: %v", name, err)
	}

	data, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("reading fixture %s: %v", name, err)
	}

	return data
}

func loadExpected(t *testing.T) []expectedProduct {
	t.Helper()

	data, err := os.ReadFile(filepath.Join("testdata", "expected.json"))
	if err != nil {
		t.Fatalf("reading expected.json: %v", err)
	}

	var cases []expectedProduct

	err = json.Unmarshal(data, &cases)
	if err != nil {
		t.Fatalf("decoding expected.json: %v", err)
	}

	return cases
}

func jsonOf(t *testing.T, value any) string {
	t.Helper()

	data, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encoding: %v", err)
	}

	return string(data)
}

func TestParseFixtures(t *testing.T) {
	t.Parallel()

	cases := loadExpected(t)
	if len(cases) < 6 {
		t.Fatalf("expected at least 6 fixtures, got %d", len(cases))
	}

	for _, want := range cases {
		t.Run(want.File, func(t *testing.T) {
			t.Parallel()

			got, err := parser.Parse(readFixture(t, want.File), want.URL)
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}

			checkProduct(t, want, got)
		})
	}
}

func checkProduct(t *testing.T, want expectedProduct, got entities.CatalogProduct) {
	t.Helper()

	scalars := map[string][2]any{
		"ProductID":     {want.ProductID, got.ProductID},
		"URL":           {want.URL, got.URL},
		"VendorSlug":    {want.VendorSlug, got.VendorSlug},
		"Vendor":        {want.Vendor, got.Vendor},
		"SKU":           {want.SKU, got.SKU},
		"Name":          {want.Name, got.Name},
		"Type":          {want.Type, got.Type},
		"Category1":     {want.Category1, got.Category1},
		"Category2":     {want.Category2, got.Category2},
		"MinQuantity":   {want.MinQuantity, got.MinQuantity},
		"ParserVersion": {parser.Version, got.ParserVersion},
	}

	for name, pair := range scalars {
		if pair[0] != pair[1] {
			t.Errorf("%s: want %v, got %v", name, pair[0], pair[1])
		}
	}

	for name, pair := range map[string][2]any{
		"Price":      {want.Price, got.Price},
		"HasVAT":     {want.HasVAT, got.HasVAT},
		"VATPercent": {want.VATPercent, got.VATPercent},
		"Params":     {nonNil(want.Params), nonNil(gotParams(got.Params))},
		"Images":     {nonNil(want.Images), nonNil(got.Images)},
	} {
		if jsonOf(t, pair[0]) != jsonOf(t, pair[1]) {
			t.Errorf("%s: want %s, got %s", name, jsonOf(t, pair[0]), jsonOf(t, pair[1]))
		}
	}

	if !strings.HasPrefix(got.Description, want.DescriptionStart) {
		t.Errorf("Description: want prefix %q, got %.200q", want.DescriptionStart, got.Description)
	}

	if want.DescriptionStart != "" && len(got.Description) < 40 {
		t.Errorf("Description is too short: %q", got.Description)
	}
}

func nonNil[T any](values []T) []T {
	if values == nil {
		return []T{}
	}

	return values
}

func TestParseNotProduct(t *testing.T) {
	t.Parallel()

	_, err := parser.Parse(
		[]byte("<html><body><h1>Redirecting</h1></body></html>"),
		"https://store.softline.ru/zoho/x-1/",
	)
	if !errors.Is(err, parser.ErrNotProduct) {
		t.Fatalf("want ErrNotProduct, got %v", err)
	}
}

func TestParseMissingCategoryFallsBackToBreadcrumbs(t *testing.T) {
	t.Parallel()

	name := "zoho_87026-6n-251900.html.gz"
	page := readFixture(t, name)
	page = bytes.ReplaceAll(page, []byte(`"item_category"`), []byte(`"x_category"`))
	page = bytes.ReplaceAll(page, []byte(`"item_category2"`), []byte(`"x_category2"`))

	got, err := parser.Parse(page, "https://store.softline.ru/zoho/87026-6n-251900/")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}

	if got.Category1 != "Управление бизнесом, CRM/ERP" || got.Category2 != "Системы автоматизации" {
		t.Errorf("breadcrumb fallback: got %q / %q", got.Category1, got.Category2)
	}
}

func TestParseJSONWinsOverURLProductID(t *testing.T) {
	t.Parallel()

	page := readFixture(t, "zoho_87026-6n-251900.html.gz")

	got, err := parser.Parse(page, "https://store.softline.ru/zoho/87026-6n-999999/")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}

	if got.ProductID != 251900 {
		t.Errorf("ProductID: want 251900 (JSON), got %d", got.ProductID)
	}
}

func TestParseUnparsablePrice(t *testing.T) {
	t.Parallel()

	page := readFixture(t, "zoho_87026-6n-251900.html.gz")
	page = bytes.Replace(page, []byte(`"price": "472912"`), []byte(`"price": "abc"`), 1)

	if _, err := parser.Parse(page, "https://store.softline.ru/zoho/87026-6n-251900/"); err == nil {
		t.Fatal("want an error for a non-numeric price")
	}
}

func gotParams(params []entities.CatalogParam) []expectedParam {
	result := make([]expectedParam, 0, len(params))
	for _, param := range params {
		result = append(result, expectedParam{Name: param.Name, Value: param.Value})
	}

	return result
}

func syntheticPage(products ...string) []byte {
	var out strings.Builder

	out.WriteString(`<html><body><h1 class="b-product-head__name">Card</h1><script>`)

	for _, product := range products {
		out.WriteString(`window.state = {"product": ` + product + `};`)
	}

	out.WriteString(`</script></body></html>`)

	return []byte(out.String())
}

func TestParsePicksProductBlockMatchingTheAddress(t *testing.T) {
	t.Parallel()

	const (
		pageURL     = "https://store.softline.ru/zoho/card-200"
		recommended = `{"id": 100, "minQuantity": 1, "price": "1.00"}`
		wanted      = `{"id": 200, "minQuantity": 1, "price": "2.00"}`
	)

	got, err := parser.Parse(syntheticPage(recommended, wanted), pageURL)
	if err != nil || got.ProductID != 200 || got.Price == nil || *got.Price != "2.00" {
		t.Fatalf("the second block must win: %+v, %v", got, err)
	}

	got, err = parser.Parse(syntheticPage(wanted), pageURL)
	if err != nil || got.ProductID != 200 {
		t.Fatalf("a lone block is taken: %+v, %v", got, err)
	}

	// A lone block with another id keeps the old behaviour (the log reports the difference).
	got, err = parser.Parse(syntheticPage(recommended), pageURL)
	if err != nil || got.ProductID != 100 {
		t.Fatalf("a lone block is taken as it is: %+v, %v", got, err)
	}

	_, err = parser.Parse(syntheticPage(recommended, `{"id": 300, "price": "3.00"}`), pageURL)
	if !errors.Is(err, parser.ErrProductDataAmbiguous) {
		t.Fatalf("several blocks without a match must not be guessed: %v", err)
	}
}

func TestParseCollapsesCategorySpaces(t *testing.T) {
	t.Parallel()

	page := []byte(`<html><body><h1 class="b-product-head__name">Card</h1><script>
		{"product": {"id": 7, "price": "1"}}
		"ecommerceProductList": [{"item_category": "Anti  virus", "item_category2": " For  home "}]
	</script></body></html>`)

	got, err := parser.Parse(page, "https://store.softline.ru/zoho/card-7")
	if err != nil || got.Category1 != "Anti virus" || got.Category2 != "For home" {
		t.Fatalf("categories: %q / %q, %v", got.Category1, got.Category2, err)
	}
}

func TestParseCompletesSchemeRelativeImages(t *testing.T) {
	t.Parallel()

	page := []byte(`<html><body><h1 class="b-product-head__name">Card</h1>
		<ul class="b-hardware-gallery__list"><li><img src="//img.softline.com/mcf/ab/img1/origin-0x0.jpg"></li></ul>
		<script>{"product": {"id": 7, "price": "1"}}</script></body></html>`)

	got, err := parser.Parse(page, "https://store.softline.ru/zoho/card-7")
	if err != nil || len(got.Images) != 1 || got.Images[0] != "https://img.softline.com/mcf/ab/img1/origin-0x0.jpg" {
		t.Fatalf("images: %v, %v", got.Images, err)
	}
}
