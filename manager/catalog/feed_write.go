package catalog

import (
	"bufio"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

const (
	feedShopName    = "Softline"
	feedShopCompany = "Softline"
	feedShopURL     = "https://store.softline.ru"
	feedUnits       = "шт"
	feedPriceTags   = 11 // price_1 … price_11.
	feedFirstParam  = 1001
)

var feedPriceRe = regexp.MustCompile(`^\d+(\.\d+)?$`)

// feedParamIDs is the fixed dictionary of the characteristics the feed carries; the order gives the ids.
func feedParamIDs() map[string]feedParam {
	names := []string{
		"Тип лицензии", "Срок действия", "Платформа", "Версия", "Способ доставки", "Тип организации", "Номер версии",
	}
	ids := make(map[string]feedParam, len(names))

	for i, name := range names {
		ids[strings.ToLower(name)] = feedParam{id: feedFirstParam + i, name: name}
	}

	return ids
}

type feedParam struct {
	id   int
	name string
}

// writeFeedHead writes the document start, the currencies and the categories.
func writeFeedHead(out *bufio.Writer, report *FeedReport, categories map[[2]string]int64) error {
	first, second := sortedCategoryPairs(categories)

	var head strings.Builder

	head.WriteString("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n")
	head.WriteString("<yml_catalog date=\"" + report.FeedDate + "\">\n  <shop>\n")
	head.WriteString("    <name>" + feedEscape(feedShopName) + "</name>\n")
	head.WriteString("    <company>" + feedEscape(feedShopCompany) + "</company>\n")
	head.WriteString("    <url>" + feedEscape(feedShopURL) + "</url>\n")
	head.WriteString("    <currencies>\n      <currency id=\"RUB\" rate=\"1\"/>\n    </currencies>\n")
	head.WriteString("    <categories>\n")

	for _, pair := range first {
		fmt.Fprintf(&head, "      <category id=\"%d\">%s</category>\n", categories[pair], feedEscape(feedText(pair[0])))
	}

	for _, pair := range second {
		parent, ok := categories[[2]string{pair[0], ""}]
		if !ok {
			return fmt.Errorf("category %q has no first-level entry", pair[0]) //nolint:err113 // Contract violation.
		}

		fmt.Fprintf(&head, "      <category id=\"%d\" parentId=\"%d\">%s</category>\n",
			categories[pair], parent, feedEscape(feedText(pair[1])))
	}

	head.WriteString("    </categories>\n    <offers>\n")

	report.Categories1, report.Categories2 = len(first), len(second)
	report.Categories = len(first) + len(second)

	if _, err := out.WriteString(head.String()); err != nil {
		return fmt.Errorf("writing feed head: %w", err)
	}

	return nil
}

// offerState carries what the offers loop accumulates between products.
type offerState struct {
	categories      map[[2]string]int64
	params          map[string]feedParam
	includeUnpriced bool
	vendorCodes     map[string]int
}

func newOfferState(categories map[[2]string]int64, includeUnpriced bool) *offerState {
	return &offerState{
		categories: categories, params: feedParamIDs(), includeUnpriced: includeUnpriced,
		vendorCodes: make(map[string]int),
	}
}

// finish counts the vendor codes shared by several products.
func (s *offerState) finish(report *FeedReport) {
	for _, n := range s.vendorCodes {
		if n > 1 {
			report.DuplicateVendorCodes++
			report.DuplicateVendorCodeOffers += n
		}
	}

	if known := report.Offers; known > 0 {
		report.VATFalseShare = float64(report.VATFalse) / float64(known)
	}
}

// writeProduct writes the offer of the product or counts why it was skipped.
func (s *offerState) writeProduct(out *bufio.Writer, p *entities.CatalogProduct, report *FeedReport) error {
	name, vendor, link := feedText(p.Name), feedText(p.Vendor), strings.TrimSpace(p.URL)

	switch {
	case vendor == "":
		report.SkippedNoVendor++

		return nil
	case name == "":
		report.SkippedNoName++

		return nil
	case link == "":
		report.SkippedNoURL++

		return nil
	}

	price, status := s.price(p)
	switch status {
	case priceMissing:
		report.SkippedNoPrice++

		return nil
	case priceBad:
		report.SkippedBadPrice++

		return nil
	case priceOK, priceAbsentAllowed:
	}

	categoryID, ok := s.categoryID(p)
	if !ok {
		report.SkippedNoCategory++

		return nil
	}

	text, generated := s.renderOffer(p, name, vendor, price, categoryID)
	if _, err := out.WriteString(text); err != nil {
		return fmt.Errorf("writing offer %d: %w", p.ProductID, err)
	}

	s.account(p, price, generated, report)

	return nil
}

func (s *offerState) account(p *entities.CatalogProduct, price string, generated bool, report *FeedReport) {
	report.Offers++

	if code := feedText(p.SKU); code != "" {
		s.vendorCodes[code]++
	}

	if price == "" {
		report.OffersWithoutPrice++
	}

	if len(p.Images) == 0 || strings.TrimSpace(p.Images[0]) == "" {
		report.OffersWithoutPicture++
	}

	if generated {
		report.OffersWithGeneratedDesc++
	}

	switch {
	case p.HasVAT == nil:
		report.VATUnknown++
	case !*p.HasVAT:
		report.VATFalse++
	}
}

type priceStatus int

const (
	priceOK priceStatus = iota
	priceAbsentAllowed
	priceMissing
	priceBad
)

// price returns the decimal price of the product and what the feed does with it.
func (s *offerState) price(p *entities.CatalogProduct) (string, priceStatus) {
	if p.Price == nil || strings.TrimSpace(*p.Price) == "" {
		if s.includeUnpriced {
			return "", priceAbsentAllowed
		}

		return "", priceMissing
	}

	value := strings.TrimSpace(*p.Price)
	if !feedPriceRe.MatchString(value) {
		return "", priceBad
	}

	if parsed, err := strconv.ParseFloat(value, 64); err != nil || parsed <= 0 {
		if s.includeUnpriced {
			return "", priceAbsentAllowed
		}

		return "", priceMissing
	}

	return value, priceOK
}

// categoryID picks the second-level category, falling back to the first level.
func (s *offerState) categoryID(p *entities.CatalogProduct) (int64, bool) {
	c1, c2 := feedText(p.Category1), feedText(p.Category2)
	if c1 == "" {
		return 0, false
	}

	if c2 != "" {
		if id, ok := s.categories[[2]string{c1, c2}]; ok {
			return id, true
		}
	}

	id, ok := s.categories[[2]string{c1, ""}]

	return id, ok
}

// renderOffer builds the text of one offer; the bool tells whether the description was generated.
func (s *offerState) renderOffer(
	p *entities.CatalogProduct, name, vendor, price string, categoryID int64,
) (string, bool) {

	var b strings.Builder

	tag := func(name, value string) {
		b.WriteString("        <" + name + ">" + feedEscape(value) + "</" + name + ">\n")
	}

	fmt.Fprintf(&b, "      <offer id=\"%d\">\n", p.ProductID)
	tag("name", name)
	tag("vendor", vendor)

	if code := feedText(p.SKU); code != "" {
		tag("vendorCode", code)
	}

	tag("units", feedUnits)
	tag("url", strings.TrimSpace(p.URL))
	tag("currencyId", "RUB")
	tag("categoryId", strconv.FormatInt(categoryID, 10))

	description, generated := feedDescription(p, name, vendor)
	tag("description", description)

	if price != "" {
		tag("price", price)

		for i := 1; i <= feedPriceTags; i++ {
			tag("price_"+strconv.Itoa(i), price)
		}
	}

	if len(p.Images) > 0 && strings.TrimSpace(p.Images[0]) != "" {
		tag("picture", strings.TrimSpace(p.Images[0]))
	}

	s.writeParams(&b, p)
	b.WriteString("      </offer>\n")

	return b.String(), generated
}

func (s *offerState) writeParams(b *strings.Builder, p *entities.CatalogProduct) {
	seen := make(map[int]bool)

	for _, param := range p.Params {
		known, ok := s.params[strings.ToLower(feedText(param.Name))]
		value := feedText(param.Value)

		if !ok || value == "" || seen[known.id] {
			continue
		}

		seen[known.id] = true

		fmt.Fprintf(
			b,
			"        <param id=\"%d\" name=\"%s\">%s</param>\n",
			known.id,
			feedEscape(known.name),
			feedEscape(value),
		)
	}
}

// feedDescription returns the product description or, when it is empty, a sentence built from the card.
func feedDescription(p *entities.CatalogProduct, name, vendor string) (string, bool) {
	if description := strings.TrimSpace(p.Description); description != "" {
		return description, false
	}

	category := feedText(p.Category1)
	if c2 := feedText(p.Category2); c2 != "" {
		category += " > " + c2
	}

	return name + ". Производитель: " + vendor + ". Категория: " + category + ".", true
}

// feedText collapses whitespace so that a single-line field stays on one line.
func feedText(value string) string {
	return strings.Join(strings.Fields(value), " ")
}

// feedEscape escapes the text for XML and drops the characters XML 1.0 cannot carry.
func feedEscape(value string) string {
	var b strings.Builder

	b.Grow(len(value) + len(value)/8)

	for i := 0; i < len(value); {
		r, size := utf8.DecodeRuneInString(value[i:])
		i += size

		switch {
		case r == utf8.RuneError && size == 1:
			continue
		case r == '&':
			b.WriteString("&amp;")
		case r == '<':
			b.WriteString("&lt;")
		case r == '>':
			b.WriteString("&gt;")
		case r == '"':
			b.WriteString("&quot;")
		case r == '\'':
			b.WriteString("&apos;")
		case r == '\t' || r == '\n' || (r >= 0x20 && r <= 0xD7FF) || (r >= 0xE000 && r <= 0xFFFD) || r >= 0x10000:
			b.WriteRune(r)
		}
	}

	return b.String()
}
