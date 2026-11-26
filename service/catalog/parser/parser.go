// Package parser turns a store.softline.ru product page into an entities.CatalogProduct.
package parser

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/net/html"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source"
)

// Version is bumped whenever the extraction rules change, so that stored products can be re-parsed.
const Version = 1

// ErrNotProduct means the page has no product card (a redirect or a stub page).
var ErrNotProduct = errors.New("page is not a product card")

var (
	productKeyPattern   = regexp.MustCompile(`"product"\s*:\s*\{`)
	ecommerceKeyPattern = regexp.MustCompile(`"ecommerceProductList"\s*:\s*\[`)
	decimalPattern      = regexp.MustCompile(`^\d+(\.\d+)?$`)
	urlProductID        = regexp.MustCompile(`-(\d+)$`)
)

type productJSON struct {
	ID          int64           `json:"id"`
	Type        string          `json:"type"`
	MinQuantity int             `json:"minQuantity"`
	Price       json.RawMessage `json:"price"`
	HasVAT      *bool           `json:"hasVat"`
	VATPercents *int            `json:"vatPercents"`
}

type ecommerceJSON struct {
	Brand         string `json:"item_brand"`
	Category      string `json:"item_category"`
	Category2     string `json:"item_category2"`
	Variant       string `json:"item_variant"`
	SuperCategory string `json:"super_category"`
}

// Parse extracts a product from the HTML of a card page; pageURL is the canonical address of the card.
func Parse(page []byte, pageURL string) (entities.CatalogProduct, error) {
	vendorSlug, urlID, err := splitURL(pageURL)
	if err != nil {
		return entities.CatalogProduct{}, err
	}

	root, err := source.ParseHTML(page)
	if err != nil {
		return entities.CatalogProduct{}, fmt.Errorf("parsing catalog page %s: %w", pageURL, err)
	}

	heading := findHeading(root)
	if heading == nil {
		return entities.CatalogProduct{}, ErrNotProduct
	}

	data, err := findProductJSON(page, urlID)
	if err != nil {
		return entities.CatalogProduct{}, fmt.Errorf("reading product data on %s: %w", pageURL, err)
	}

	price, err := parsePrice(data.Price)
	if err != nil {
		return entities.CatalogProduct{}, fmt.Errorf("reading price on %s: %w", pageURL, err)
	}

	item := findEcommerce(page)
	crumbs := breadcrumbs(root)

	product := entities.CatalogProduct{
		ProductID:     data.ID,
		URL:           pageURL,
		VendorSlug:    vendorSlug,
		Vendor:        vendorName(root, item),
		SKU:           sku(root, item),
		Name:          cleanText(source.Text(heading)),
		Type:          productType(data, item),
		Category1:     collapseSpaces(firstNonEmpty(item.Category, at(crumbs, 0))),
		Category2:     collapseSpaces(firstNonEmpty(item.Category2, at(crumbs, 1))),
		Price:         price,
		HasVAT:        data.HasVAT,
		VATPercent:    data.VATPercents,
		MinQuantity:   max(data.MinQuantity, 1),
		Description:   description(root),
		Params:        mainParams(root),
		Images:        images(root),
		ParserVersion: Version,
	}

	if product.ProductID == 0 {
		product.ProductID = urlID // The JSON wins over the address; the address is only a fallback.
	}

	if product.ProductID == 0 {
		return entities.CatalogProduct{}, fmt.Errorf("product id not found on %s", pageURL)
	}

	return product, nil
}

func splitURL(pageURL string) (string, int64, error) {
	parsed, err := url.Parse(pageURL)
	if err != nil {
		return "", 0, fmt.Errorf("parsing page url %q: %w", pageURL, err)
	}

	segments := strings.FieldsFunc(parsed.Path, func(r rune) bool { return r == '/' })
	if len(segments) == 0 {
		return "", 0, fmt.Errorf("page url %q has no path", pageURL)
	}

	var id int64

	if match := urlProductID.FindStringSubmatch(segments[len(segments)-1]); match != nil {
		id, _ = strconv.ParseInt(match[1], 10, 64)
	}

	return segments[0], id, nil
}

func findHeading(root *html.Node) *html.Node {
	for node := range source.Elements(root, "h1") {
		if source.HasClass(node, "b-product-head__name") {
			return node
		}
	}

	return nil
}

// ErrProductDataAmbiguous means the page holds several product objects and none of them is the card of the
// address, so taking any of them could store another product's data under this card.
var ErrProductDataAmbiguous = errors.New("several product objects, none matches the page address")

// findProductJSON decodes the flat `"product": {...}` objects of the page state (other objects named "product"
// without an id are skipped) and picks the one whose id is the id from the address. A lone object is taken
// as it is; several objects without a match are an error.
func findProductJSON(page []byte, urlID int64) (productJSON, error) {
	var found []productJSON

	for _, loc := range productKeyPattern.FindAllIndex(page, -1) {
		var data productJSON

		decoder := json.NewDecoder(bytes.NewReader(page[loc[1]-1:]))
		if decoder.Decode(&data) != nil || data.ID == 0 {
			continue
		}

		if urlID != 0 && data.ID == urlID {
			return data, nil
		}

		found = append(found, data)
	}

	switch len(found) {
	case 0:
		return productJSON{}, errors.New("product data not found")
	case 1:
		return found[0], nil
	default:
		return productJSON{}, ErrProductDataAmbiguous
	}
}

func findEcommerce(page []byte) ecommerceJSON {
	loc := ecommerceKeyPattern.FindIndex(page)
	if loc == nil {
		return ecommerceJSON{}
	}

	var items []ecommerceJSON

	decoder := json.NewDecoder(bytes.NewReader(page[loc[1]-1:]))
	if decoder.Decode(&items) != nil || len(items) == 0 {
		return ecommerceJSON{}
	}

	return items[0]
}

// parsePrice returns nil for a missing price ("on request") and a decimal string otherwise.
func parsePrice(raw json.RawMessage) (*string, error) {
	text := strings.Trim(strings.TrimSpace(string(raw)), `"`)
	if text == "" || text == "null" {
		return nil, nil //nolint:nilnil // A missing price is a valid state, not an error.
	}

	if !decimalPattern.MatchString(text) {
		return nil, fmt.Errorf("unexpected price %q", text)
	}

	return &text, nil
}

func productType(data productJSON, item ecommerceJSON) string {
	return firstNonEmpty(data.Type, item.SuperCategory)
}

func sku(root *html.Node, item ecommerceJSON) string {
	if item.Variant != "" {
		return strings.TrimSpace(item.Variant)
	}

	if node := source.FirstClass(root, "js-code-value"); node != nil {
		return source.Text(node)
	}

	// Cards without a price carry no copy button, the article stays in the delivery specs.
	for item := range source.Elements(root, "li") {
		if !source.HasClass(item, "b-product-specs__item") {
			continue
		}

		if param := specPair(item); param.Name == "Артикул" && param.Value != "" {
			return param.Value
		}
	}

	return ""
}

func vendorName(root *html.Node, item ecommerceJSON) string {
	for span := range source.Elements(root, "span") {
		if !strings.HasPrefix(source.Text(span), "Производитель:") {
			continue
		}

		for link := range source.Elements(span, "a") {
			if name := source.Text(link); name != "" {
				return name
			}
		}
	}

	return strings.TrimSpace(item.Brand)
}

func breadcrumbs(root *html.Node) []string {
	var result []string

	for node := range source.Elements(root, "li") {
		if !source.HasClass(node, "b-breadcrumbs__item") {
			continue
		}

		for name := range source.Elements(node, "span") {
			if source.Attr(name, "itemprop") == "name" {
				result = append(result, source.Text(name))

				break
			}
		}
	}

	return result
}

func description(root *html.Node) string {
	for item := range source.Elements(root, "li") {
		if source.Attr(item, "id") != "description-block" {
			continue
		}

		for node := range source.Elements(item, "div") {
			if source.HasClass(node, "b-pure-content") {
				return blockText(node)
			}
		}
	}

	return ""
}

// mainParams reads the pairs of the "Основные характеристики" block; other blocks (system requirements,
// delivery) are not characteristics of the product itself.
func mainParams(root *html.Node) []entities.CatalogParam {
	for title := range source.Elements(root, "h3") {
		if !source.HasClass(title, "b-product-specs__title") || source.Text(title) != "Основные характеристики" {
			continue
		}

		var params []entities.CatalogParam

		for item := range source.Elements(title.Parent, "li") {
			if !source.HasClass(item, "b-product-specs__item") {
				continue
			}

			param := specPair(item)
			if param.Name != "" && param.Value != "" {
				params = append(params, param)
			}
		}

		return params
	}

	return nil
}

func specPair(item *html.Node) entities.CatalogParam {
	var param entities.CatalogParam

	for node := range source.Elements(item, "span") {
		switch {
		case source.HasClass(node, "b-product-specs__label"):
			param.Name = source.Text(node)
		case source.HasClass(node, "b-product-specs__value"):
			param.Value = source.Text(node)
		}
	}

	param.Name, param.Value = cleanText(param.Name), cleanText(param.Value)

	return param
}

// cleanText decodes entities that the site escapes twice (a literal &quot; in a product name).
func cleanText(text string) string {
	return strings.Join(strings.Fields(html.UnescapeString(text)), " ")
}

// collapseSpaces trims the text and folds every run of whitespace into one space, the same way the feed
// compares category names.
func collapseSpaces(text string) string {
	return strings.Join(strings.Fields(text), " ")
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			return value
		}
	}

	return ""
}

func at(values []string, index int) string {
	if index < len(values) {
		return values[index]
	}

	return ""
}
