package roseltorg

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"

	"golang.org/x/net/html"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source"
)

const (
	ID          = "roseltorg"
	DefaultURL  = "https://www.roseltorg.ru"
	resultClass = "js-etp-procedure-grid-item"
)

type Connector struct {
	client   *http.Client
	endpoint *url.URL
}

func New(client *http.Client, endpoint *url.URL) *Connector {
	return &Connector{client: client, endpoint: endpoint}
}

func (c *Connector) Capabilities() source.Capabilities {
	return source.Capabilities{UnorderedPublication: true}
}

func (c *Connector) List(ctx context.Context, query source.ListQuery) (source.ListPage, error) {
	page, err := source.PageNumber(query.Cursor)
	if err != nil {
		return source.ListPage{}, err
	}
	address := c.endpoint.JoinPath("procedures/search")
	address.RawQuery = url.Values{"place": {"com"}, "section": {"business"}, "page": {strconv.Itoa(page - 1)}}.Encode()
	raw, _, err := source.Fetch(ctx, c.client, source.HTTPRequest{Method: http.MethodGet, URL: address})
	result := source.ListPage{Raw: raw.Data, MediaType: raw.MediaType}
	if err != nil {
		return result, err
	}

	root, err := source.ParseHTML(raw.Data)
	if err != nil {
		return result, err
	}
	grid := source.FirstClass(root, "js-etp-procedure-grid")
	if grid == nil {
		return result, errors.New("roseltorg procedure grid is missing")
	}
	seen := make(map[string]bool)
	for row := range source.Elements(grid, "div") {
		if !source.HasClass(row, resultClass) {
			continue
		}
		item, ok := c.summary(row)
		if !ok {
			return result, errors.New("roseltorg lot has no public detail URL")
		}
		if !seen[item.Key.ExternalID] {
			result.Observations = append(result.Observations, item)
			seen[item.Key.ExternalID] = true
		}
	}

	result.End, err = pageBoundary(root, page-1)
	if err != nil {
		return result, err
	}
	if !result.End && len(result.Observations) == 0 {
		return result, errors.New("roseltorg returned an empty page with pagination")
	}
	if !result.End {
		result.NextCursor = strconv.Itoa(page + 1)
	}

	return result, nil
}

func pageBoundary(root *html.Node, current int) (bool, error) {
	pager := source.FirstClass(root, "pagination")
	if pager == nil {
		return false, errors.New("roseltorg pagination is missing")
	}
	active := source.FirstClass(pager, "pagination__link--active")
	if active == nil || pageIndex(active) != current {
		return false, errors.New("roseltorg returned a different page")
	}
	next := source.FirstClass(pager, "pagination__btn--next")
	if next != nil {
		if pageIndex(next) != current+1 {
			return false, errors.New("roseltorg next page does not match the current page")
		}
		return false, nil
	}
	if source.FirstClass(pager, "pagination__separator") != nil {
		return false, errors.New("roseltorg pagination is missing the continuation")
	}
	for marker := range source.Elements(pager, "button") {
		if source.HasClass(marker, "pagination__link") && pageIndex(marker) > current {
			return false, errors.New("roseltorg pagination has later pages without a continuation")
		}
	}

	return true, nil
}

func pageIndex(marker *html.Node) int {
	address, err := url.Parse(source.Attr(marker, "data-href"))
	if err != nil {
		return -1
	}
	page, err := strconv.Atoi(address.Query().Get("page"))
	if err != nil || page < 0 {
		return -1
	}

	return page
}

func (c *Connector) Card(ctx context.Context, query source.CardQuery) (source.Card, error) {
	address := c.endpoint.JoinPath("procedure", query.Key.ExternalID)
	raw, _, err := source.Fetch(ctx, c.client, source.HTTPRequest{Method: http.MethodGet, URL: address})
	result := source.Card{Raw: []source.RawResponse{raw}}
	if err != nil {
		return result, err
	}

	root, err := source.ParseHTML(raw.Data)
	if err != nil {
		return result, err
	}

	record, err := parseLot(root, query)
	if err != nil {
		return result, err
	}
	record.URL = address.String()
	record.Files = publicFiles(root, address)
	record.AttachmentsComplete = true
	result.Record = record

	return result, nil
}

func (c *Connector) Attachment(ctx context.Context, request source.AttachmentRequest) (source.AttachmentResult, error) {
	return source.Download(ctx, c.client, request)
}

func (c *Connector) summary(row *html.Node) (entities.ProcurementSummary, bool) {
	for link := range source.Elements(row, "a") {
		if !source.HasClass(link, "search-results__link--description") {
			continue
		}

		address, err := c.endpoint.Parse(source.Attr(link, "href"))
		if err != nil || address.Host != c.endpoint.Host || !strings.HasPrefix(address.Path, "/procedure/") {
			continue
		}
		number, lot, ok := strings.Cut(strings.TrimPrefix(address.Path, "/procedure/"), "/")
		if !ok || number == "" || lot == "" {
			continue
		}
		summary := entities.ProcurementSummary{
			Key:    entities.ProcurementKey{Source: ID, ExternalID: number + "/" + lot},
			Number: number, Title: source.Text(link), URL: address.String(),
			Status: entities.ProcurementStatusUnknown,
		}
		for node := range source.Elements(row, "time") {
			if summary.PublishedAt == nil {
				summary.PublishedAt = source.ParseMoscowDate(source.Attr(node, "datetime"))
			} else if summary.Deadline == nil {
				summary.Deadline = source.ParseMoscowDate(source.Attr(node, "datetime"))
			}
		}

		return summary, true
	}

	return entities.ProcurementSummary{}, false
}

func parseLot(root *html.Node, query source.CardQuery) (entities.ProcurementCard, error) {
	record := entities.ProcurementCard{ProcurementSummary: query.Summary}
	record.Key = query.Key
	number, lot, ok := strings.Cut(query.Key.ExternalID, "/")
	if !ok || lot == "" {
		return record, errors.New("roseltorg card key has no lot number")
	}
	for title := range source.Elements(root, "h1") {
		if source.HasClass(title, "lot-expand-text__text") {
			record.Title = source.Text(title)
			break
		}
	}
	if record.Title == "" {
		return record, errors.New("roseltorg lot title is missing")
	}

	record.Number, record.Currency = number, "RUB"
	record.Lots = []entities.ProcurementLot{{ID: lot, Number: lot, Subject: record.Title}}
	record.Properties = make(map[string]string)
	for node := range source.Elements(root, "h3") {
		if !source.HasClass(node, "lot-common-info__headline") || node.Parent == nil {
			continue
		}
		label := source.Text(node)
		record.Properties[label] = strings.TrimSpace(strings.TrimPrefix(source.Text(node.Parent), label))
	}

	return record, nil
}

func publicFiles(root *html.Node, address *url.URL) []entities.ProcurementFile {
	seen := make(map[string]bool)
	var files []entities.ProcurementFile
	for node := range source.Elements(root, "a") {
		ref := source.Attr(node, "href")
		if ref == "" || !strings.Contains(ref, "/procedure/") {
			continue
		}
		parsed, err := address.Parse(ref)
		if err != nil || parsed.Host != address.Host || seen[parsed.String()] {
			continue
		}
		extension := strings.ToLower(path.Ext(parsed.Path))
		switch extension {
		case ".pdf", ".doc", ".docx", ".xls", ".xlsx", ".zip":
			seen[parsed.String()] = true
			files = append(files, entities.ProcurementFile{
				ID: path.Base(parsed.Path), URL: parsed.String(), Name: source.Text(node),
			})
		}
	}

	return files
}
