package b2bcenter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source"
)

const (
	ID         = "b2bcenter"
	DefaultURL = "https://www.b2b-center.ru"

	searchPath  = "site/api/v1/market-search/"
	marketNext  = "/app/market-next/"
	searchLimit = "20"
)

// searchQueries is the fixed query set. The first, empty query has no text filter: the API then honours
// sort=date_desc and returns the 20 newest purchases of all categories, which is the freshness channel
// for incremental polls. With a non-empty query the API ignores sort=date_desc and returns the 20 most
// relevant records instead, so the software queries only add relevant records and do not follow publication order.
// A guest cannot page the search API (every page returns the same records), so each query yields at most 20 records.
func searchQueries() []string {
	return []string{
		"",
		"программное обеспечение", "лицензия", "лицензии на программное обеспечение", "подписка",
		"право использования программы", "неисключительные права", "продление лицензий", "антивирус",
		"1С", "Kaspersky", "Касперского", "Microsoft", "Контур", "СКЗИ", "сертификат ЭЦП",
		"облачный сервис", "SaaS", "техническая поддержка программного", "сопровождение программного",
	}
}

var (
	tagPattern      = regexp.MustCompile(`<[^>]*>`)
	tradePathSuffix = regexp.MustCompile(`/tenders?-(\d+)/?$`)
)

type Connector struct {
	client   *http.Client
	endpoint *url.URL
}

func New(client *http.Client, endpoint *url.URL) *Connector {
	scoped := *client
	scoped.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 || req.URL.Scheme != endpoint.Scheme || req.URL.Host != endpoint.Host || req.URL.User != nil {
			return errors.New("invalid B2B-Center redirect")
		}
		if previous := tradeIDInPath(via[0].URL.Path); previous != "" && previous != tradeIDInPath(req.URL.Path) {
			return errors.New("B2B-Center redirect changed procedure")
		}
		if client.CheckRedirect != nil {
			return client.CheckRedirect(req, via)
		}
		return nil
	}
	return &Connector{client: &scoped, endpoint: endpoint}
}

// Capabilities keeps retries on the newest results, which can disappear while a text search is failing.
func (c *Connector) Capabilities() source.Capabilities {
	return source.Capabilities{}
}

// List reads up to 20 records of one search query; the cursor is its 1-based position in searchQueries.
// An unreadable or out-of-range cursor (for example after the query set changed) restarts from the first query.
// From, To and PublishedSince are not used: the API has no date filter and a poll always covers the query set.
func (c *Connector) List(ctx context.Context, query source.ListQuery) (source.ListPage, error) {
	queries := searchQueries()
	page, err := source.PageNumber(query.Cursor)
	if err != nil || page > len(queries) {
		page = 1
	}

	address := c.endpoint.JoinPath(searchPath)
	values := url.Values{
		"fz_type": {"all"}, "company_type": {"2"}, "mod_derivatives": {"false"}, "mod_phrase": {"false"},
		"page_size": {searchLimit}, "sort": {"date_desc"}, "macro_trade_type": {"buy"}, "tab": {"actual"},
		"is_seo": {"0"},
	}
	if text := queries[page-1]; text != "" {
		values.Set("query", text)
	}
	address.RawQuery = values.Encode()
	raw, _, err := source.Fetch(ctx, c.client, source.HTTPRequest{Method: http.MethodGet, URL: address})
	result := source.ListPage{Raw: raw.Data, MediaType: raw.MediaType}
	if err != nil {
		return result, err
	}

	var response searchResponse
	if err = json.Unmarshal(raw.Data, &response); err != nil || response.Trades == nil {
		return result, errors.New("B2B-Center returned an invalid list")
	}
	seen := make(map[int64]bool, len(*response.Trades))
	for _, record := range *response.Trades {
		summary, ok := c.summary(record)
		if !ok || seen[record.ID] {
			continue
		}
		if summary.PublishedAt == nil {
			// An undated record would fail the whole poll, so take the date from its card, as roseltorg does.
			dated, dateErr := c.publicationDate(ctx, summary)
			if dateErr != nil {
				return result, dateErr
			}
			if dated.IsZero() {
				continue
			}
			summary.PublishedAt = &dated
		}
		seen[record.ID] = true
		result.Observations = append(result.Observations, summary)
	}
	result.SetPageBoundary(page, page >= len(queries))

	return result, nil
}

func (c *Connector) publicationDate(ctx context.Context, summary entities.ProcurementSummary) (time.Time, error) {
	address, err := c.cardURL(summary.CardURL)
	if err != nil {
		return time.Time{}, err
	}
	notice, err := c.readNotice(ctx, new(source.Card), address, summary.Key.ExternalID)
	if err != nil {
		var response *source.HTTPError
		if errors.As(err, &response) && (response.Status == http.StatusNotFound || response.Status == http.StatusGone) {
			return time.Time{}, nil
		}

		return time.Time{}, fmt.Errorf("reading B2B-Center procurement %s publication date: %w", summary.Number, err)
	}

	if date := source.ParseMoscowDate(notice.published); date != nil {
		return *date, nil
	}
	return time.Time{}, nil
}

// summary reports false for a record with a foreign host, a path without its own ID, or a missing ID.
func (c *Connector) summary(record trade) (entities.ProcurementSummary, bool) {
	cardURL, err := c.cardURL(record.URL)
	if err != nil || record.ID <= 0 ||
		!strings.HasSuffix(strings.TrimSuffix(cardURL.Path, "/"), "-"+strconv.FormatInt(record.ID, 10)) {
		// Searches highlight and truncate the description differently. The card supplies the stable title.
		return entities.ProcurementSummary{}, false
	}
	id := strconv.FormatInt(record.ID, 10)
	deadline := source.ParseMoscowDate(record.Deadline)
	status := entities.ProcurementStatusUnknown
	if deadline != nil && deadline.After(time.Now()) {
		// The list is read from the "actual" tab; the card confirms the exact stage.
		status = entities.ProcurementStatusOpen
	}

	return entities.ProcurementSummary{
		Key:    entities.ProcurementKey{Source: ID, ExternalID: id},
		Number: id, URL: cardURL.String(), CardURL: cardURL.String(),
		Status:       status,
		PublishedAt:  source.ParseMoscowDate(record.Published),
		Deadline:     deadline,
		InitialPrice: rublePrice(plainText(record.Price), ""),
		CustomerName: strings.Join(strings.Fields(html.UnescapeString(record.Organizer)), " "),
	}, true
}

func tradeIDInPath(addressPath string) string {
	addressPath = strings.TrimSuffix(strings.TrimSuffix(addressPath, "/"), "/"+positionsAction)
	if match := tradePathSuffix.FindStringSubmatch(addressPath); len(match) == 2 {
		return match[1]
	}
	return ""
}

// cardURL makes the list link absolute on the configured host and drops the tracking fragment.
func (c *Connector) cardURL(ref string) (*url.URL, error) {
	address, err := c.endpoint.Parse(ref)
	if err != nil || ref == "" || address.Host != c.endpoint.Host ||
		address.Scheme != c.endpoint.Scheme || address.User != nil ||
		(!strings.HasPrefix(address.Path, "/market/") && !strings.HasPrefix(address.Path, marketNext)) ||
		!tradePathSuffix.MatchString(address.Path) {

		return nil, errors.New("invalid B2B-Center card URL")
	}
	if strings.HasPrefix(address.Path, marketNext) && isMarketResearch(address.Path) {
		return nil, errors.New("invalid B2B-Center market-next card URL")
	}
	address.Fragment, address.RawFragment, address.RawQuery = "", "", ""
	if !strings.HasSuffix(address.Path, "/") {
		address.Path += "/"
	}

	return address, nil
}

func (c *Connector) Attachment(context.Context, source.AttachmentRequest) (source.AttachmentResult, error) {
	return source.AttachmentResult{}, fmt.Errorf(
		"B2B-Center documents are not available publicly: %w", source.ErrAttachmentURLUnavailable,
	)
}

// plainText removes search highlighting and other markup from list text.
func plainText(value string) string {
	return html.UnescapeString(tagPattern.ReplaceAllString(value, ""))
}

func firstLine(value string) string {
	for line := range strings.SplitSeq(value, "\n") {
		if line = strings.Join(strings.Fields(line), " "); line != "" {
			return line
		}
	}

	return ""
}
