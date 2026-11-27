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

// searchQueries is the fixed software-related query set. A guest cannot page the search API
// (every page returns the same newest records), so one List call reads the newest records of one query.
var searchQueries = []string{
	"программное обеспечение", "лицензия", "лицензии на программное обеспечение", "подписка",
	"право использования программы", "неисключительные права", "продление лицензий", "антивирус",
	"1С", "Kaspersky", "Касперского", "Microsoft", "Контур", "СКЗИ", "сертификат ЭЦП",
	"облачный сервис", "SaaS", "техническая поддержка программного", "сопровождение программного",
}

var (
	tagPattern      = regexp.MustCompile(`<[^>]*>`)
	tradePathSuffix = regexp.MustCompile(`/tender-(\d+)/?$`)
)

type Connector struct {
	client   *http.Client
	endpoint *url.URL
}

func New(client *http.Client, endpoint *url.URL) *Connector {
	return &Connector{client: client, endpoint: endpoint}
}

// Capabilities: each poll rereads the same bounded query set, so known records are not reported as updated
// and publication order across queries is not monotonic; the cursor is the stable query index.
func (c *Connector) Capabilities() source.Capabilities {
	return source.Capabilities{StableCursor: true}
}

// List reads the newest actual purchases of one search query. The cursor is the index of that query.
// From, To and PublishedSince are not used: the API has no date filter and a poll always covers the query set.
func (c *Connector) List(ctx context.Context, query source.ListQuery) (source.ListPage, error) {
	index, err := queryIndex(query.Cursor)
	if err != nil {
		return source.ListPage{}, err
	}

	address := c.endpoint.JoinPath(searchPath)
	address.RawQuery = url.Values{
		"query": {searchQueries[index]}, "fz_type": {"all"}, "company_type": {"2"},
		"mod_derivatives": {"false"}, "mod_phrase": {"false"}, "page_size": {searchLimit},
		"sort": {"date_desc"}, "macro_trade_type": {"buy"}, "tab": {"actual"}, "is_seo": {"0"},
	}.Encode()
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
		if seen[record.ID] {
			continue
		}
		summary, summaryErr := c.summary(record)
		if summaryErr != nil {
			return result, summaryErr
		}
		seen[record.ID] = true
		result.Observations = append(result.Observations, summary)
	}

	if index+1 >= len(searchQueries) {
		result.End = true
	} else {
		result.NextCursor = strconv.Itoa(index + 1)
	}

	return result, nil
}

func queryIndex(cursor string) (int, error) {
	if cursor == "" {
		return 0, nil
	}
	index, err := strconv.Atoi(cursor)
	if err != nil || index < 0 || index >= len(searchQueries) {
		return 0, errors.New("invalid B2B-Center query cursor")
	}

	return index, nil
}

func (c *Connector) summary(record trade) (entities.ProcurementSummary, error) {
	cardURL, err := c.cardURL(record.URL)
	if err != nil || record.ID <= 0 || !strings.HasSuffix(strings.TrimSuffix(cardURL.Path, "/"), "-"+strconv.FormatInt(record.ID, 10)) {
		return entities.ProcurementSummary{}, errors.New("B2B-Center list contains a procedure without a valid ID or URL")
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
		Title:  firstLine(plainText(record.Description)),
		Status: status, OriginalStatus: "",
		PublishedAt:  source.ParseMoscowDate(record.Published),
		Deadline:     deadline,
		CustomerName: strings.Join(strings.Fields(html.UnescapeString(record.Organizer)), " "),
	}, nil
}

// cardURL makes the list link absolute on the configured host and drops the tracking fragment.
func (c *Connector) cardURL(ref string) (*url.URL, error) {
	address, err := c.endpoint.Parse(ref)
	if err != nil || ref == "" || address.Host != c.endpoint.Host ||
		(!strings.HasPrefix(address.Path, "/market/") && !strings.HasPrefix(address.Path, marketNext)) ||
		!tradePathSuffix.MatchString(address.Path) {

		return nil, errors.New("invalid B2B-Center card URL")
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
