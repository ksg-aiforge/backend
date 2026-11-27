package rts

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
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
)

type Connector struct {
	client   *http.Client
	endpoint *url.URL
}

func New(client *http.Client, endpoint *url.URL) *Connector {
	return &Connector{client: client, endpoint: endpoint}
}

func (c *Connector) Capabilities() source.Capabilities {
	return source.Capabilities{PublishedNewestFirst: true}
}

func (c *Connector) List(ctx context.Context, query source.ListQuery) (source.ListPage, error) {
	page, err := source.PageNumber(query.Cursor)
	if err != nil {
		return source.ListPage{}, err
	}
	// Leave time to store the page before the poll lease expires.
	ctx, cancel := context.WithTimeout(ctx, listTimeout)
	defer cancel()

	address := c.endpoint.JoinPath("search/etps/rts-tender")
	address.Path += "/"
	address.RawQuery = url.Values{"page": {strconv.Itoa(page)}}.Encode()
	raw, _, err := source.Fetch(ctx, c.client, source.HTTPRequest{Method: http.MethodGet, URL: address})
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
		return result, err
	}

	seen := make(map[string]bool)
	cards := 0
	for node := range source.Elements(root, "div") {
		if !source.HasClass(node, cardClass) {
			continue
		}
		cards++
		record := c.summary(node)
		if record.Key.ExternalID == "" || seen[record.Key.ExternalID] {
			continue
		}
		seen[record.Key.ExternalID] = true
		result.Observations = append(result.Observations, record)
	}
	last, err := endOfResults(root, page, cards)
	if err != nil {
		return result, err
	}
	confirmed, err := c.confirmStatuses(ctx, result.Observations, query.PublishedSince)
	if err != nil {
		result.Observations = nil
		return result, err
	}

	result.SetPageBoundary(page, last)
	result.Observations = confirmed

	return result, nil
}

func (c *Connector) confirmStatuses(
	ctx context.Context, records []entities.ProcurementSummary, publishedSince time.Time,
) ([]entities.ProcurementSummary, error) {

	confirmed := make([]entities.ProcurementSummary, 0, len(records))
	for _, record := range records {
		if !publishedSince.IsZero() && record.PublishedAt != nil && record.PublishedAt.Before(publishedSince) {
			confirmed = append(confirmed, record)
			continue
		}
		if record.Status == entities.ProcurementStatusUnknown && record.CardURL != "" {
			card, err := c.Card(ctx, source.CardQuery{Key: record.Key, CardURL: record.CardURL, Summary: record})
			if err != nil {
				var response *source.HTTPError
				if errors.As(err, &response) &&
					(response.Status == http.StatusNotFound || response.Status == http.StatusGone) {

					continue
				}
				return nil, fmt.Errorf("confirming RTS procurement %s status: %w", record.Number, err)
			}
			record.Status = card.Record.Status
			record.OriginalStatus = card.Record.OriginalStatus
			record.PublishedAt = cmp.Or(record.PublishedAt, card.Record.PublishedAt)
		}
		if record.Status != entities.ProcurementStatusUnknown {
			confirmed = append(confirmed, record)
		}
	}
	return confirmed, nil
}

func endOfResults(root *html.Node, page, cards int) (bool, error) {
	fields := make(map[string]string)
	for node := range source.Elements(root, "input") {
		fields[source.Attr(node, "name")] = source.Attr(node, "value")
	}

	if reported, err := strconv.Atoi(fields["Page"]); err != nil || reported != page {
		return false, errors.New("RTS aggregator returned a different page")
	}
	total, err := strconv.Atoi(fields["AllCount"])
	if err != nil || total < 0 {
		return false, errors.New("RTS aggregator result count is missing")
	}
	size, err := strconv.Atoi(fields["PageSize"])
	if err != nil || size < 1 {
		return false, errors.New("RTS aggregator page size is missing")
	}
	last := page*size >= total
	expected := min(size, max(0, total-(page-1)*size))
	if cards < expected {
		return false, errors.New("RTS aggregator returned fewer cards than the reported page size")
	}

	return last, nil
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
		result.Record.Lots = []entities.ProcurementLot{{ID: summary.Number, Subject: summary.Title, Items: items}}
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
		if parsed.Host == c.endpoint.Host && strings.HasPrefix(parsed.Path, "/search/number/") &&
			summary.CardURL == "" {

			summary.CardURL = parsed.String()
		}
	}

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
		for row := range source.Elements(table, "tr") {
			if source.HasClass(row, "card-table__additional-info") {
				if len(positions) > 0 {
					applyOKPD2(&positions[len(positions)-1], row)
				}
				continue
			}
			var name string
			for cell := range source.Elements(row, "td") {
				if source.HasClass(cell, "position-counter") {
					continue
				}
				if name = source.Text(cell); name != "" {
					break
				}
			}
			if name != "" {
				positions = append(positions, entities.ProcurementItem{Name: name})
			}
		}
	}

	return positions
}

func applyOKPD2(item *entities.ProcurementItem, row *html.Node) {
	item.OKPD2 = source.Text(source.FirstClass(row, "okpd2-code"))
	var description []string
	if name := strings.TrimSpace(strings.TrimLeft(source.Text(source.FirstClass(row, "okpd2-name")), "-–— ")); name != "" {
		description = append(description, name)
	}
	if source.FirstClass(row, "okpd2-state__prohibition") != nil {
		description = append(description, "запрет иностранного происхождения")
	} else if source.FirstClass(row, "okpd2-state__limitation") != nil {
		description = append(description, "ограничение иностранного происхождения")
	}
	item.Description = strings.Join(description, " · ")
}
