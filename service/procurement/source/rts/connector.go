package rts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/html"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source"
)

const (
	ID          = "rts"
	DefaultURL  = "https://www.b2b-center.ru"
	channel     = "b2b-center"
	cardClass   = "card-item"
	listTimeout = 90 * time.Second
	// Large pages exist on the aggregator; the limit applies to successful list responses only.
	listBodyLimit = 32 << 20
	// The search returns at most ten cards per request; a larger page is rejected.
	pageSize = 10
	// notificationStatusOpen is the "accepting applications" value of the aggregator filter.
	notificationStatusOpen = 1
	openOriginalStatus     = "Прием заявок"
	xsrfCookie             = "XSRF-TOKEN"

	// The case is small procurements (ZMO) only. Federal-law 44 and 223 procurements and commercial ones (COM)
	// are other scopes with their own flows and are left out of this source on purpose.
	searchZMO    = true
	searchLaw44  = false
	searchLaw223 = false
	searchCOM    = false
)

type Connector struct {
	client   *http.Client
	endpoint *url.URL
	logger   *slog.Logger

	mu   sync.Mutex
	xsrf *xsrfSession
}

func New(client *http.Client, endpoint *url.URL) *Connector {
	return &Connector{client: client, endpoint: endpoint, logger: slog.Default()}
}

func (c *Connector) Capabilities() source.Capabilities {
	return source.Capabilities{PublishedNewestFirst: true}
}

// List reads small procurements open for submissions from the aggregator search that its own page uses.
// The filter supplies a default status when the list card has no explicit status. The caller applies the
// cutoff by publication date because the search is sorted by publication date, newest first.
func (c *Connector) List(ctx context.Context, query source.ListQuery) (source.ListPage, error) {
	cursor, err := parseListCursor(query.Cursor)
	if err != nil {
		return source.ListPage{}, err
	}
	// Leave time to store the page before the poll lease expires.
	ctx, cancel := context.WithTimeout(ctx, listTimeout)
	defer cancel()

	page := cursor.Skip/pageStep + 1
	raw, err := c.search(ctx, cursor.Skip)
	result := source.ListPage{Raw: raw.Data, MediaType: raw.MediaType}
	if err != nil {
		return result, fmt.Errorf(
			"reading RTS list page %d (%d bytes, %q): %w",
			page,
			len(raw.Data),
			raw.MediaType,
			err,
		)
	}
	root, err := source.ParseHTML(raw.Data)
	if err != nil {
		c.resetSession()
		return result, err
	}

	var cards []entities.ProcurementSummary
	for node := range source.Elements(root, "div") {
		if source.HasClass(node, cardClass) {
			cards = append(cards, c.summary(node))
		}
	}
	last, err := endOfResults(root, cursor.Skip, len(cards))
	if err != nil {
		c.resetSession()
		return result, err
	}
	fresh, next, err := cursor.advance(cards, last)
	if err != nil {
		c.resetSession()
		return result, err
	}

	result.Observations = c.listObservations(ctx, page, fresh, len(cards))
	result.End, result.NextCursor = last, next

	return result, nil
}

func (c *Connector) listObservations(
	ctx context.Context, page int, fresh []entities.ProcurementSummary, cards int,
) []entities.ProcurementSummary {

	var observations []entities.ProcurementSummary
	seen := make(map[string]bool)
	skipped := 0
	for _, record := range fresh {
		if record.Key.ExternalID == "" {
			skipped++
			continue
		}
		if seen[record.Key.ExternalID] {
			continue
		}
		seen[record.Key.ExternalID] = true
		if record.OriginalStatus == "" {
			record.Status, record.OriginalStatus = entities.ProcurementStatusOpen, openOriginalStatus
		}
		observations = append(observations, record)
	}
	if skipped > 0 {
		c.logger.InfoContext(
			ctx, "RTS list cards without a market-lk link skipped", "page", page, "skipped", skipped, "cards", cards,
		)
	}

	return observations
}

// search posts the filter of the aggregator page. The service accepts it only with the XSRF cookie of the search page,
// echoed in a header. The session is kept between pages and refreshed once when the service rejects it.
func (c *Connector) search(ctx context.Context, skip int) (source.RawResponse, error) {
	body, marshalErr := json.Marshal(searchBody(skip))
	if marshalErr != nil {
		return source.RawResponse{}, errors.New("building RTS search request")
	}
	address := c.endpoint.JoinPath("search/ajax/search")
	for attempt := 0; ; attempt++ {
		session, cached, sessionErr := c.session(ctx, attempt > 0)
		if sessionErr != nil {
			return source.RawResponse{}, sessionErr
		}
		raw, _, err := source.Fetch(ctx, c.client, source.HTTPRequest{
			Method:           http.MethodPost,
			URL:              address,
			Body:             body,
			SuccessBodyLimit: listBodyLimit,
			Headers: http.Header{
				"Cookie":           {session.cookie},
				"X-Xsrf-Token":     {session.token},
				"X-Requested-With": {"XMLHttpRequest"},
				"Referer":          {c.searchPage().String()},
			},
		})
		var response *source.HTTPError
		if attempt == 0 && cached && errors.As(err, &response) &&
			(response.Status == http.StatusBadRequest ||
				response.Status == http.StatusForbidden ||
				response.Status == http.StatusNotFound) {

			continue
		}

		return raw, err
	}
}

func (c *Connector) resetSession() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.xsrf = nil
}

type xsrfSession struct {
	cookie string
	token  string
}

// searchPage is the page of the aggregator search. It hands out the XSRF cookie to clients of any kind,
// while the home page answers 403 to a client that is not a browser.
func (c *Connector) searchPage() *url.URL {
	address := c.endpoint.JoinPath("search/etps/rts-tender")
	address.Path += "/"

	return address
}

// session returns the cached XSRF session, or reads a new one from the search page.
// cached tells whether the returned session was not fetched by this call.
func (c *Connector) session(ctx context.Context, refresh bool) (xsrfSession, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.xsrf != nil && !refresh {
		return *c.xsrf, true, nil
	}
	c.xsrf = nil
	_, headers, err := source.Fetch(ctx, c.client, source.HTTPRequest{Method: http.MethodGet, URL: c.searchPage()})
	if err != nil {
		return xsrfSession{}, false, fmt.Errorf("reading RTS aggregator session: %w", err)
	}
	var session xsrfSession
	var cookies []string
	for _, cookie := range (&http.Response{Header: headers}).Cookies() {
		cookies = append(cookies, cookie.Name+"="+cookie.Value)
		if cookie.Name == xsrfCookie {
			session.token = cookie.Value
		}
	}
	if session.token == "" {
		return xsrfSession{}, false, errors.New("RTS aggregator did not set the XSRF cookie")
	}
	session.cookie = strings.Join(cookies, "; ")
	c.xsrf = &session

	return session, false, nil
}

// searchBody is the filter of the aggregator page: small procurements (ZMO) open for submissions.
func searchBody(skip int) map[string]any {
	empty := []any{}
	return map[string]any{
		"filter": map[string]any{
			"contractStatuses":     empty,
			"notificationStatuses": []int{notificationStatusOpen},
			"isSearch223":          searchLaw223,
			"isSearch44":           searchLaw44,
			"isSearch615":          false,
			"isSearchCOM":          searchCOM,
			"isSearchZMO":          searchZMO,
			"isSearchSP":           false,
			"isSearchRFP":          false,
			"customerIds":          empty,
			"deliveryRegionIds":    empty,
			"etpCodes":             empty,
			"inn":                  nil,
			"innConcurents":        nil,
			"innOrganizers":        nil,
			"nmcIds":               empty,
			"number":               nil,
			"okeiCodes":            empty,
			"okpd2Codes":           empty,
			"ktruCodes":            empty,
			"preferenseIds":        empty,
			"pwsIds":               empty,
			"regionIds":            empty,
			"restrict":             empty,
			"stateAtMarketPlace":   empty,
			"truName":              nil,
			"isExactMatch":         false,
			"isSearchAttachment":   false,
			"isSmp":                nil,
		},
		"isAscendingSorting": false,
		"searchQuery":        "",
		"skip":               skip,
		"sort":               "PublishDate",
		"top":                pageSize,
		"type":               1,
	}
}

func endOfResults(root *html.Node, skip, cards int) (bool, error) {
	var total int
	var found bool
	for node := range source.Elements(root, "input") {
		if source.Attr(node, "name") == "AllCount" {
			count, err := strconv.Atoi(source.Attr(node, "value"))
			if err != nil || count < 0 {
				break
			}
			total, found = count, true
			break
		}
	}
	if !found {
		return false, errors.New("RTS aggregator result count is missing")
	}
	if skip == 0 && (total == 0 || cards == 0) {
		// An empty first page is more likely a captcha or a rejected session than an empty search.
		return false, errors.New("RTS aggregator returned no cards for the first page")
	}
	expected := min(pageSize, max(0, total-skip))
	if cards < expected {
		return false, errors.New("RTS aggregator returned fewer cards than the reported page size")
	}

	if cards > expected {
		return false, errors.New("RTS aggregator returned more cards than the reported page size")
	}

	return skip+cards >= total, nil
}

func (c *Connector) Card(ctx context.Context, query source.CardQuery) (source.Card, error) {
	endpoint, err := c.endpoint.Parse(query.CardURL)
	if err != nil || endpoint.Host != c.endpoint.Host || !strings.HasPrefix(endpoint.Path, "/search/number/") {
		return source.Card{}, errors.New("RTS aggregator card URL is missing")
	}
	raw, _, err := source.Fetch(ctx, c.client, source.HTTPRequest{Method: http.MethodGet, URL: endpoint})
	result := source.Card{Raw: []source.RawResponse{raw}}
	if err != nil {
		return result, err
	}
	root, err := source.ParseHTML(raw.Data)
	if err != nil {
		return result, err
	}
	summary := c.summary(root)
	if summary.Key != query.Key || summary.Title == "" {
		return result, errors.New("RTS aggregator detail does not contain the requested original number")
	}
	summary.CardURL = endpoint.String()
	if summary.PublishedAt == nil {
		summary.PublishedAt = query.Summary.PublishedAt
	}
	if summary.Deadline == nil {
		summary.Deadline = query.Summary.Deadline
	}
	result.Record = entities.ProcurementCard{
		ProcurementSummary:  summary,
		AttachmentsComplete: true,
	}
	result.Record.Organizer.Name = annotatedText(root, "OrganizationName")
	result.Record.InitialPrice, result.Record.Currency = initialPrice(root)
	if items := parsePositions(root); len(items) > 0 {
		// RTS lists positions of the procurement itself, with no independent lot or lot price.
		result.Record.Lots = []entities.ProcurementLot{{Subject: summary.Title, Items: items}}
	}

	return result, nil
}

func (c *Connector) Attachment(ctx context.Context, request source.AttachmentRequest) (source.AttachmentResult, error) {
	return source.Download(ctx, c.client, request)
}

func (c *Connector) summary(root *html.Node) entities.ProcurementSummary {
	summary := entities.ProcurementSummary{Channel: channel, Status: entities.ProcurementStatusUnknown}
	summary.Title = annotatedText(root, "PurchaseName")
	summary.OriginalStatus = originalStatus(root)
	switch strings.Join(strings.Fields(strings.ReplaceAll(strings.ToLower(summary.OriginalStatus), "ё", "е")), " ") {
	case "прием заявок":
		summary.Status = entities.ProcurementStatusOpen
	case "рассмотрение заявок",
		"завершен",
		"завершена",
		"отменен",
		"отменена",
		"процедура завершена",
		"заключение договоров",
		"заключение контракта":
		summary.Status = entities.ProcurementStatusClosed
	}
	c.readLinks(root, &summary)

	for node := range source.Elements(root, "time") {
		parsed := source.ParseMoscowDate(source.Attr(node, "datetime"))
		if parsed == nil {
			continue
		}
		if summary.PublishedAt == nil {
			summary.PublishedAt = parsed
			continue
		}
		summary.Deadline = parsed
		break
	}

	return summary
}

func (c *Connector) readLinks(root *html.Node, summary *entities.ProcurementSummary) {
	var cardID string
	var ambiguousCard bool
	for anchor := range source.Elements(root, "a") {
		ref := source.Attr(anchor, "href")
		parsed, err := c.endpoint.Parse(ref)
		if err != nil || ref == "" {
			continue
		}
		host := strings.ToLower(parsed.Hostname())
		if host == "market-lk.rts-tender.ru" && summary.URL == "" {
			id := parsed.Query().Get("Id")
			if id != "" {
				summary.Number, summary.URL = id, parsed.String()
				summary.Key = entities.ProcurementKey{Source: ID, ExternalID: id}
			}
		}
		if parsed.Host != c.endpoint.Host {
			continue
		}
		id := listCardID(parsed.Path)
		if id == "" {
			continue
		}
		if cardID == "" {
			cardID, summary.CardURL = id, parsed.String()
		} else if id != cardID {
			ambiguousCard = true
		}
	}
	if ambiguousCard {
		summary.CardURL = ""
	}
}

func initialPrice(root *html.Node) (*string, string) {
	card := source.FirstClass(root, cardClass)
	if card == nil {
		return nil, ""
	}
	for cell := range source.Elements(card, "div") {
		if source.Attr(cell, "itemprop") != "priceSpecification" ||
			source.Text(source.FirstClass(cell, "card-item__properties-name")) != "Начальная цена" {

			continue
		}
		var amount, currency string
		for node := range source.Elements(cell, "meta") {
			switch source.Attr(node, "itemprop") {
			case "price":
				amount = strings.TrimSpace(source.Attr(node, "content"))
			case "priceCurrency":
				currency = strings.TrimSpace(source.Attr(node, "content"))
			}
		}
		if amount != "" {
			return &amount, currency
		}
	}
	return nil, ""
}

func originalStatus(root *html.Node) string {
	card := source.FirstClass(root, cardClass)
	if card == nil {
		return ""
	}
	for node := range source.Elements(card, "div") {
		if source.HasClass(node, "card-item__properties-cell") &&
			source.Text(source.FirstClass(node, "card-item__properties-name")) == "Статус" {

			return source.Text(source.FirstClass(node, "card-item__properties-desc"))
		}
	}

	return ""
}

func annotatedText(root *html.Node, annotation string) string {
	for node := range source.Elements(root, "") {
		if source.Attr(node, "data-annotation") == annotation {
			if text := source.Text(node); text != "" {
				return text
			}
		}
	}

	return ""
}

// parsePositions reads the nested position table: a name row (leading cells are empty or hold the counter) and an
// optional additional-info row with the OKPD2 code and the foreign-origin restriction mark for the previous position.
func parsePositions(root *html.Node) []entities.ProcurementItem {
	var positions []entities.ProcurementItem
	for table := range source.Elements(root, "table") {
		if !source.HasClass(table, "tru-position-table") {
			continue
		}
		position := -1
		for row := range source.Elements(table, "tr") {
			if source.HasClass(row, "card-table__additional-info") {
				if position >= 0 {
					applyOKPD2(&positions[position], row)
					position = -1
				}
				continue
			}
			position = -1
			if name := positionName(row); name != "" {
				position = len(positions)
				positions = append(positions, entities.ProcurementItem{Name: name})
			}
		}
	}

	return positions
}

func positionName(row *html.Node) string {
	for cell := range source.Elements(row, "td") {
		if source.HasClass(cell, "position-counter") {
			continue
		}
		if name := source.Text(cell); name != "" {
			return name
		}
	}

	return ""
}

func applyOKPD2(item *entities.ProcurementItem, row *html.Node) {
	item.OKPD2 = source.Text(source.FirstClass(row, "okpd2-code"))
	var description []string
	name := source.Text(source.FirstClass(row, "okpd2-name"))
	if name = strings.TrimSpace(strings.TrimLeft(name, "-–— ")); name != "" {
		description = append(description, name)
	}
	if source.FirstClass(row, "okpd2-state__prohibition") != nil {
		description = append(description, "запрет иностранного происхождения")
	} else if source.FirstClass(row, "okpd2-state__limitation") != nil {
		description = append(description, "ограничение иностранного происхождения")
	}
	item.Description = strings.Join(description, " · ")
}
