package catalog

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const maxFeedProblems = 20

var feedNumberRe = regexp.MustCompile(`^\d+([.,]\d+)?$`)

type feedCategoryXML struct {
	ID       string `xml:"id,attr"`
	ParentID string `xml:"parentId,attr"`
	Name     string `xml:",chardata"`
}

type feedParamXML struct {
	ID    string `xml:"id,attr"`
	Name  string `xml:"name,attr"`
	Value string `xml:",chardata"`
}

type feedAnyXML struct {
	XMLName xml.Name
	Value   string `xml:",chardata"`
}

type feedOfferXML struct {
	XMLName     xml.Name       `xml:"offer"`
	ID          string         `xml:"id,attr"`
	Name        string         `xml:"name"`
	Vendor      string         `xml:"vendor"`
	VendorCode  string         `xml:"vendorCode"`
	URL         string         `xml:"url"`
	CurrencyID  string         `xml:"currencyId"`
	CategoryID  string         `xml:"categoryId"`
	Description string         `xml:"description"`
	Params      []feedParamXML `xml:"param"`
	Other       []feedAnyXML   `xml:",any"`
}

// feedChecker reads the written feed back token by token and records every violation.
type feedChecker struct {
	checks     *FeedChecks
	categories map[string]string // id -> parentId.
	offers     map[string]struct{}
	parents    bool
}

func (c *feedChecker) problemf(flag *bool, format string, args ...any) {
	*flag = false
	c.checks.ProblemsTotalCount++

	if len(c.checks.Problems) >= maxFeedProblems {
		c.checks.ProblemsTruncated = true

		return
	}

	c.checks.Problems = append(c.checks.Problems, fmt.Sprintf(format, args...))
}

// checkFeed verifies the feed read from r against the rules of the Dealmate requirements; wantSum is the
// checksum computed while writing.
func checkFeed(r io.Reader, wantSum string) FeedChecks {
	checks := FeedChecks{
		OfferIDsUnique: true, CategoryIDsUnique: true, CategoryRefsValid: true, ParentRefsValid: true,
		ParamIDsNumeric: true, NumbersValid: true, RequiredFieldsSet: true, ValidUTF8XML: true,
		DateFormatValid: true, ChecksumMatches: true, OffersNonEmpty: true,
	}
	checker := &feedChecker{
		checks: &checks, categories: make(map[string]string), offers: make(map[string]struct{}),
	}
	hash := sha256.New()
	decoder := xml.NewDecoder(io.TeeReader(r, hash))
	decoder.Strict = true

	checker.scan(decoder)
	checker.verifyParents()

	// The decoder stops at the end of the root element; the hash must cover the rest of the file as well.
	_, _ = io.Copy(io.Discard, io.TeeReader(r, hash))

	if got := hex.EncodeToString(hash.Sum(nil)); got != wantSum {
		checker.problemf(&checks.ChecksumMatches, "checksum of the file %s differs from the written %s", got, wantSum)
	}

	if checks.OffersChecked == 0 {
		checker.problemf(&checks.OffersNonEmpty, "the feed has no offers")
	}

	checks.Passed = checks.OfferIDsUnique && checks.CategoryIDsUnique && checks.CategoryRefsValid &&
		checks.ParentRefsValid && checks.ParamIDsNumeric && checks.NumbersValid && checks.RequiredFieldsSet &&
		checks.ValidUTF8XML && checks.DateFormatValid && checks.ChecksumMatches && checks.OffersNonEmpty

	return checks
}

func (c *feedChecker) scan(decoder *xml.Decoder) {
	for {
		token, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			return
		}

		if err != nil {
			c.problemf(&c.checks.ValidUTF8XML, "xml error: %v", err)

			return
		}

		start, ok := token.(xml.StartElement)
		if !ok {
			continue
		}

		if !c.element(decoder, start) {
			return
		}
	}
}

// element handles one start element and returns false when the scan must stop.
func (c *feedChecker) element(decoder *xml.Decoder, start xml.StartElement) bool {
	switch start.Name.Local {
	case "yml_catalog":
		c.checkDate(start)
	case "category":
		var category feedCategoryXML
		if err := decoder.DecodeElement(&category, &start); err != nil {
			c.problemf(&c.checks.ValidUTF8XML, "category: %v", err)

			return false
		}

		c.checkCategory(&category)
	case "offer":
		c.verifyParents()

		var offer feedOfferXML
		if err := decoder.DecodeElement(&offer, &start); err != nil { //nolint:musttag // XMLName must stay untagged.
			c.problemf(&c.checks.ValidUTF8XML, "offer: %v", err)

			return false
		}

		c.checkOffer(&offer)
	}

	return true
}

func (c *feedChecker) checkDate(start xml.StartElement) {
	for _, attr := range start.Attr {
		if attr.Name.Local != "date" {
			continue
		}

		if _, err := time.Parse(feedDateLayout, attr.Value); err != nil {
			c.problemf(&c.checks.DateFormatValid, "date %q does not match %s", attr.Value, feedDateLayout)
		}

		return
	}

	c.problemf(&c.checks.DateFormatValid, "yml_catalog has no date")
}

func (c *feedChecker) checkCategory(category *feedCategoryXML) {
	c.checks.CategoriesChecked++

	if _, err := strconv.ParseInt(category.ID, 10, 64); err != nil {
		c.problemf(&c.checks.RequiredFieldsSet, "category id %q is not numeric", category.ID)
	}

	if strings.TrimSpace(category.Name) == "" {
		c.problemf(&c.checks.RequiredFieldsSet, "category %s has no name", category.ID)
	}

	if _, dup := c.categories[category.ID]; dup {
		c.problemf(&c.checks.CategoryIDsUnique, "category id %s repeats", category.ID)
	}

	c.categories[category.ID] = category.ParentID
}

// verifyParents checks every parentId once, when the categories section is over.
func (c *feedChecker) verifyParents() {
	if c.parents {
		return
	}

	c.parents = true

	for id, parent := range c.categories {
		if parent == "" {
			continue
		}

		if _, ok := c.categories[parent]; !ok {
			c.problemf(&c.checks.ParentRefsValid, "category %s refers to missing parent %s", id, parent)
		}
	}
}

func (c *feedChecker) checkOffer(offer *feedOfferXML) {
	c.checks.OffersChecked++

	if offer.ID == "" {
		c.problemf(&c.checks.RequiredFieldsSet, "offer without id")
	} else if _, dup := c.offers[offer.ID]; dup {
		c.problemf(&c.checks.OfferIDsUnique, "offer id %s repeats", offer.ID)
	}

	c.offers[offer.ID] = struct{}{}

	required := [][2]string{
		{"name", offer.Name}, {"vendor", offer.Vendor}, {"url", offer.URL}, {"description", offer.Description},
	}
	for _, field := range required {
		if strings.TrimSpace(field[1]) == "" {
			c.problemf(&c.checks.RequiredFieldsSet, "offer %s has empty %s", offer.ID, field[0])
		}
	}

	if offer.CurrencyID != "RUB" {
		c.problemf(&c.checks.RequiredFieldsSet, "offer %s has currencyId %q", offer.ID, offer.CurrencyID)
	}

	if _, ok := c.categories[offer.CategoryID]; !ok {
		c.problemf(&c.checks.CategoryRefsValid, "offer %s refers to missing category %q", offer.ID, offer.CategoryID)
	}

	for _, param := range offer.Params {
		if _, err := strconv.ParseInt(param.ID, 10, 64); err != nil {
			c.problemf(&c.checks.ParamIDsNumeric, "offer %s has param id %q", offer.ID, param.ID)
		}
	}

	c.checkNumbers(offer)
}

func (c *feedChecker) checkNumbers(offer *feedOfferXML) {
	for _, other := range offer.Other {
		name := other.XMLName.Local
		if name != "price" && name != "cost_price" && name != "weight" && !strings.HasPrefix(name, "price_") {
			continue
		}

		value := strings.ReplaceAll(strings.TrimSpace(other.Value), " ", "")
		if !feedNumberRe.MatchString(value) {
			c.problemf(&c.checks.NumbersValid, "offer %s has %s %q", offer.ID, name, other.Value)

			continue
		}

		if name == "price" {
			if parsed, err := strconv.ParseFloat(strings.ReplaceAll(value, ",", "."), 64); err != nil || parsed <= 0 {
				c.problemf(&c.checks.NumbersValid, "offer %s has non-positive price %q", offer.ID, other.Value)
			}
		}
	}
}
