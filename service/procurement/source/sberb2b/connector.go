package sberb2b

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source"
)

const (
	ID         = "sberb2b"
	DefaultURL = "https://sberb2b.ru"
	pageSize   = 25
	descending = "desc"
	receiving  = "receiving_kp"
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
	endpoint := c.endpoint.JoinPath("request/get-public-requests")
	endpoint.RawQuery = url.Values{"r_published_at": {descending}}.Encode()
	where := map[string]string{"r_public_request_status": receiving}
	if !query.PublishedSince.IsZero() {
		where["published_at"] = query.PublishedSince.In(time.FixedZone("MSK", 3*60*60)).Format(time.RFC3339)
	}
	payload, err := json.Marshal(map[string]any{
		"orderBy":    map[string]string{"r_published_at": descending},
		"selectBy":   map[string]any{"where": where},
		"pagination": map[string]int{"page": page, "size": pageSize},
		"extra":      map[string]any{"subjectDomain": nil},
	})
	if err != nil {
		return source.ListPage{}, fmt.Errorf("encoding Sber B2B search: %w", err)
	}
	raw, _, err := source.Fetch(
		ctx,
		c.client,
		source.HTTPRequest{Method: http.MethodPost, URL: endpoint, Body: payload},
	)
	result := source.ListPage{Raw: raw.Data, MediaType: raw.MediaType}
	if err != nil {
		return result, err
	}
	var decoded struct {
		Success bool `json:"success"`
		Data    struct {
			Records  []requestRecord `json:"list"`
			Total    int             `json:"total"`
			Infinite bool            `json:"infinite"`
		} `json:"data"`
	}
	if err = json.Unmarshal(raw.Data, &decoded); err != nil || !decoded.Success || decoded.Data.Records == nil {
		return result, errors.New("sber b2b returned an invalid list")
	}

	for _, record := range decoded.Data.Records {
		if record.Number == "" {
			return result, errors.New("sber b2b list contains a need without a number")
		}
		result.Observations = append(result.Observations, c.summary(record))
	}
	last := len(decoded.Data.Records) < pageSize
	if !decoded.Data.Infinite && decoded.Data.Total > 0 {
		last = page*pageSize >= decoded.Data.Total
	}
	result.SetPageBoundary(page, last)

	return result, nil
}

func (c *Connector) Card(ctx context.Context, query source.CardQuery) (source.Card, error) {
	endpoint := c.endpoint.JoinPath("needs", url.PathEscape(query.Key.ExternalID))
	raw, _, err := source.Fetch(ctx, c.client, source.HTTPRequest{Method: http.MethodGet, URL: endpoint})
	result := source.Card{Raw: []source.RawResponse{raw}}
	if err != nil {
		return result, err
	}
	root, err := source.ParseHTML(raw.Data)
	if err != nil {
		return result, err
	}

	for component := range source.Elements(root, "need-for-public-page") {
		var record requestRecord
		encoded := source.Attr(component, ":need")
		if err = json.Unmarshal([]byte(encoded), &record); err != nil {
			return result, fmt.Errorf("decoding Sber B2B page data: %w", err)
		}
		if string(record.Number) != query.Key.ExternalID || record.Name == "" {
			return result, errors.New("sber b2b returned a different need")
		}
		result.Record = c.record(record)

		return result, nil
	}

	return result, errors.New("sber b2b page has no public need data")
}

func (c *Connector) Attachment(ctx context.Context, request source.AttachmentRequest) (source.AttachmentResult, error) {
	return source.Download(ctx, c.client, request)
}

func (c *Connector) summary(record requestRecord) entities.ProcurementSummary {
	number := string(record.Number)
	status := entities.ProcurementStatusUnknown
	original := record.PublicStatus
	if original == "" {
		original = record.Status
	}
	switch strings.ToLower(original) {
	case receiving:
		status = entities.ProcurementStatusOpen
	case "finished", "closed", "cancelled", "canceled", "archived", "rejected":
		status = entities.ProcurementStatusClosed
	}

	return entities.ProcurementSummary{
		Key: entities.ProcurementKey{Source: ID, ExternalID: number}, Number: number, Title: record.Name,
		URL: c.endpoint.JoinPath("needs", number).String(), Status: status, OriginalStatus: original,
		PublishedAt: source.ParseDate(record.Published), UpdatedAt: source.ParseDate(record.Updated),
		Deadline: source.ParseDate(record.Deadline),
	}
}

func (c *Connector) record(record requestRecord) entities.ProcurementCard {
	properties := map[string]string{
		"description":  record.Condition.Comment,
		"delivery":     record.Condition.Deliveries,
		"externalUUID": record.ID,
	}
	if record.WithoutPrice != nil && *record.WithoutPrice {
		properties["нмц"] = "без НМЦ"
	}
	var categories []string
	for _, category := range record.Categories {
		if name := strings.TrimSpace(category.Name); name != "" {
			categories = append(categories, name)
		}
	}
	if len(categories) > 0 {
		properties["categories"] = strings.Join(categories, "; ")
	}
	card := entities.ProcurementCard{
		ProcurementSummary:  c.summary(record),
		Currency:            "RUB",
		Organizer:           entities.ProcurementParty{Name: record.Customer.Name, INN: record.Customer.INN},
		AttachmentsComplete: true,
		Properties:          properties,
	}
	if (record.WithoutPrice == nil || !*record.WithoutPrice) && record.Condition.Price != nil {
		price := record.Condition.Price.String()
		card.Price = &price
		if record.WithoutPrice != nil {
			card.InitialPrice = &price
		}
	}

	for _, file := range append(record.Condition.Files, record.Condition.InteractionFiles...) {
		fileName := file.OriginalName
		if fileName == "" {
			fileName = file.Name
		}
		fileURL := file.WebPath
		if fileURL == "" {
			fileURL = file.URL
		}
		address, err := c.endpoint.Parse(fileURL)
		if err == nil && fileURL != "" {
			card.Files = append(
				card.Files,
				entities.ProcurementFile{ID: file.ID, Name: fileName, URL: address.String()},
			)
		}
	}
	var items []entities.ProcurementItem
	for _, line := range record.Condition.Items {
		item := entities.ProcurementItem{ID: line.ID, Name: line.Name, Description: line.Description}
		if line.Count != nil {
			quantity := line.Count.String()
			item.Quantity = &quantity
		}
		items = append(items, item)
	}
	if len(items) > 0 {
		card.Lots = []entities.ProcurementLot{{ID: card.Number, Subject: card.Title, Price: card.Price, Items: items}}
	}

	return card
}
