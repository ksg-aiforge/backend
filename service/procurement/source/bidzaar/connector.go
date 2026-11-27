package bidzaar

import (
	"context"
	"encoding/json"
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
	ID             = "bidzaar"
	DefaultURL     = "https://bidzaar.com"
	pageSize       = 25
	publishedField = "publishDate"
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
	endpoint := c.endpoint.JoinPath("api/process/light/procedures/available")
	values := url.Values{
		"paging.page":         {strconv.Itoa(page)},
		"paging.size":         {strconv.Itoa(pageSize)},
		"sorting.key":         {publishedField},
		"sorting.direction":   {"desc"},
		"logic":               {"and"},
		"filters[0].field":    {"status"},
		"filters[0].operator": {"eq"},
		"filters[0].value":    {"1"},
	}
	if !query.PublishedSince.IsZero() {
		values.Set("filters[1].field", publishedField)
		values.Set("filters[1].operator", "gte")
		values.Set("filters[1].value", query.PublishedSince.UTC().Format(time.RFC3339))
	}
	endpoint.RawQuery = values.Encode()
	raw, _, err := source.Fetch(ctx, c.client, source.HTTPRequest{Method: http.MethodGet, URL: endpoint})
	result := source.ListPage{Raw: raw.Data, MediaType: raw.MediaType}
	if err != nil {
		return result, err
	}

	var decoded struct {
		Items []listItem `json:"items"`
		Total int        `json:"totalCount"`
	}
	if err = json.Unmarshal(raw.Data, &decoded); err != nil || decoded.Items == nil {
		return result, errors.New("bidzaar returned an invalid list")
	}
	last := page*pageSize >= decoded.Total
	if !last && len(decoded.Items) == 0 {
		return result, errors.New("bidzaar ended the list before the reported total")
	}
	for _, item := range decoded.Items {
		if item.ID == "" || item.Number == "" {
			return result, errors.New("bidzaar returned a procedure without an ID or a number")
		}
		result.Observations = append(result.Observations, c.summary(item))
	}
	result.SetPageBoundary(page, last)

	return result, nil
}

func (c *Connector) Card(ctx context.Context, query source.CardQuery) (source.Card, error) {
	address := c.endpoint.JoinPath("app/process/light", url.PathEscape(query.Key.ExternalID))
	raw, _, err := source.Fetch(ctx, c.client, source.HTTPRequest{Method: http.MethodGet, URL: address})
	result := source.Card{Raw: []source.RawResponse{raw}}
	if err != nil {
		return result, err
	}
	root, err := source.ParseHTML(raw.Data)
	if err != nil {
		return result, err
	}

	for script := range source.Elements(root, "script") {
		if source.Attr(script, "id") != "bidzaar-state" {
			continue
		}
		result.Record, err = c.decodeState([]byte(source.NodeText(script)), query.Key.ExternalID, c.downloadLinks(root))
		return result, err
	}

	return result, errors.New("bidzaar public card has no initial procedure state")
}

func (c *Connector) Attachment(ctx context.Context, request source.AttachmentRequest) (source.AttachmentResult, error) {
	return source.Download(ctx, c.client, request)
}

func (c *Connector) summary(item listItem) entities.ProcurementSummary {
	deadline := source.ParseDate(item.Deadline)
	status := entities.ProcurementStatusUnknown
	switch item.Status {
	case 1:
		status = entities.ProcurementStatusOpen
	case 2: // Bidzaar is reviewing offers after submissions ended.
		status = entities.ProcurementStatusClosed
	case 3:
		if deadline != nil && !deadline.After(time.Now()) {
			status = entities.ProcurementStatusClosed
		}
	}

	return entities.ProcurementSummary{
		Key: entities.ProcurementKey{Source: ID, ExternalID: item.ID}, Number: item.Number, Title: item.Name,
		URL: c.endpoint.JoinPath("app/process/light", item.ID).String(), Status: status,
		OriginalStatus: strconv.Itoa(item.Status),
		PublishedAt:    source.ParseDate(item.Published), Deadline: deadline,
	}
}

func (c *Connector) decodeState(
	data []byte, id string, downloads map[string]string,
) (entities.ProcurementCard, error) {

	var state map[string]json.RawMessage
	if err := json.Unmarshal(data, &state); err != nil {
		return entities.ProcurementCard{}, fmt.Errorf("decoding Bidzaar page state: %w", err)
	}

	var matched procedureData
	var positions []position
	for _, raw := range state {
		var entry struct {
			Body json.RawMessage `json:"b"`
		}
		if json.Unmarshal(raw, &entry) != nil || len(entry.Body) == 0 {
			continue
		}
		switch entry.Body[0] {
		case '{':
			var candidate procedureData
			if json.Unmarshal(entry.Body, &candidate) == nil && candidate.ID == id && candidate.General.Number != "" {
				matched = candidate
			}
		case '[':
			var candidate []position
			if json.Unmarshal(entry.Body, &candidate) == nil && len(candidate) > 0 && candidate[0].isGoodsPosition() {
				positions = candidate
			}
		}
	}

	if matched.ID == "" {
		return entities.ProcurementCard{}, errors.New("bidzaar did not return the requested procedure")
	}
	return c.record(matched, positions, downloads), nil
}

func (c *Connector) record(
	data procedureData, positions []position, downloads map[string]string,
) entities.ProcurementCard {

	general := data.General
	card := entities.ProcurementCard{
		ProcurementSummary: c.summary(listItem{
			ID: data.ID, Number: general.Number, Name: general.Name, Status: general.Status,
			Published: general.Published, Deadline: data.Parameters.Deadline,
		}),
		Currency:            data.Parameters.Currency,
		AttachmentsComplete: true,
		Properties:          map[string]string{"description": general.Description},
	}
	card.UpdatedAt = source.ParseDate(general.Modified)
	if general.Archived {
		card.Status = entities.ProcurementStatusClosed
	}
	card.Files = c.appendFiles(card.Files, general.Files, downloads)

	var items []entities.ProcurementItem
	for _, line := range positions {
		item := entities.ProcurementItem{ID: line.ID, Name: line.Name, Unit: line.Unit, Description: line.Description}
		if line.Count != nil {
			count := line.Count.String()
			item.Quantity = &count
		}
		items = append(items, item)
		card.Files = c.appendFiles(card.Files, line.Files, downloads)
	}
	if len(items) > 0 {
		card.Lots = []entities.ProcurementLot{{ID: data.ID, Subject: card.Title, Items: items}}
	}

	return card
}

func (c *Connector) downloadLinks(root *html.Node) map[string]string {
	downloads := make(map[string]string)
	for link := range source.Elements(root, "a") {
		ref := source.Attr(link, "href")
		address, err := c.endpoint.Parse(ref)
		if err != nil || address.Scheme != c.endpoint.Scheme || address.Host != c.endpoint.Host || address.User != nil {
			continue
		}
		id, found := strings.CutPrefix(address.Path, "/app/files/download/")
		if found && id != "" && !strings.Contains(id, "/") {
			downloads[id] = address.String()
		}
	}
	return downloads
}

func (c *Connector) appendFiles(
	files []entities.ProcurementFile, inputs []publicFile, downloads map[string]string,
) []entities.ProcurementFile {

	for _, input := range inputs {
		address := downloads[input.FileID]
		if address == "" && input.URL != "" {
			if parsed, err := c.endpoint.Parse(input.URL); err == nil {
				address = parsed.String()
			}
		}
		id := input.ID
		if id == "" {
			id = input.FileID
		}
		if id != "" || address != "" {
			// Keep listed files with restricted access visible to qualification.
			files = append(files, entities.ProcurementFile{ID: id, Name: input.Name, URL: address})
		}
	}
	return files
}
