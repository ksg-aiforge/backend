package clickmarket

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

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source"
)

const (
	ID         = "clickmarket"
	DefaultURL = "https://click.etpgpb.ru/api/v1/public/quote-requests"
	pageSize   = 50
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
	body, err := json.Marshal(searchRequest{
		Page: page, PerPage: pageSize, OrderBy: map[string]string{"publishedAt": "DESC"},
	})
	if err != nil {
		return source.ListPage{}, fmt.Errorf("encoding Click.Market search: %w", err)
	}

	raw, headers, err := source.Fetch(
		ctx,
		c.client,
		source.HTTPRequest{Method: http.MethodPost, URL: c.endpoint.JoinPath("search"), Body: body},
	)
	result := source.ListPage{Raw: raw.Data, MediaType: raw.MediaType}
	if err != nil {
		return result, err
	}

	var records []requestRecord
	if err = json.Unmarshal(raw.Data, &records); err != nil || records == nil {
		return result, errors.New("Click.Market returned an invalid list")
	}

	for _, record := range records {
		if record.ID == "" || record.Number == "" {
			return result, errors.New("Click.Market list contains a procedure without an ID")
		}
		result.Observations = append(result.Observations, c.summary(record))
	}
	last := len(records) < pageSize
	if total, totalErr := strconv.Atoi(headers.Get("X-Pagination-Total-Count")); totalErr == nil {
		perPage := pageSize
		if advertised, pageErr := strconv.Atoi(headers.Get("X-Pagination-Per-Page")); pageErr == nil && advertised > 0 {
			perPage = advertised
		}
		last = page*perPage >= total
		if len(records) == 0 && !last {
			return result, errors.New("Click.Market ended the list before the reported total")
		}
	}
	result.SetPageBoundary(page, last)

	return result, nil
}

func (c *Connector) Card(ctx context.Context, query source.CardQuery) (source.Card, error) {
	endpoint := c.endpoint.JoinPath(url.PathEscape(query.Key.ExternalID))
	var result source.Card
	var request requestRecord
	if err := c.getJSON(ctx, &result, endpoint, &request); err != nil {
		return result, err
	}
	if request.ID != query.Key.ExternalID || request.Number == "" {
		return result, errors.New("Click.Market returned a different procedure")
	}

	var items []item
	if err := c.getJSON(ctx, &result, endpoint.JoinPath("items"), &items); err != nil {
		return result, err
	}
	var files []attachment
	if err := c.getJSON(ctx, &result, endpoint.JoinPath("attachments"), &files); err != nil {
		return result, err
	}

	result.Record = c.record(request, items, files)
	if request.ItemsCount > len(items) || request.AttachmentsCount > len(files) || items == nil || files == nil {
		result.Partial = true
		result.Record.AttachmentsComplete = false
	}

	return result, nil
}

func (c *Connector) getJSON(ctx context.Context, card *source.Card, endpoint *url.URL, data any) error {
	raw, _, err := source.Fetch(ctx, c.client, source.HTTPRequest{Method: http.MethodGet, URL: endpoint})
	card.Raw = append(card.Raw, raw)
	if err != nil {
		return err
	}
	if err = json.Unmarshal(raw.Data, data); err != nil {
		return fmt.Errorf("decoding Click.Market response: %w", err)
	}

	return nil
}

func (c *Connector) Attachment(ctx context.Context, request source.AttachmentRequest) (source.AttachmentResult, error) {
	return source.Download(ctx, c.client, request)
}

func (c *Connector) summary(record requestRecord) entities.ProcurementSummary {
	publicURL := &url.URL{Scheme: c.endpoint.Scheme, Host: c.endpoint.Host}
	deadline := source.ParseDate(record.Deadline)
	status := entities.ProcurementStatusUnknown
	switch strings.ToLower(record.Status) {
	case "open", "pending", "published":
		status = entities.ProcurementStatusOpen
	case "review", "closed", "cancelled", "canceled", "completed", "archive", "archived":
		status = entities.ProcurementStatusClosed
	case "checkout", "auction":
		if deadline != nil && !deadline.After(time.Now()) {
			status = entities.ProcurementStatusClosed
		}
	}

	return entities.ProcurementSummary{
		Key: entities.ProcurementKey{Source: ID, ExternalID: record.ID}, Number: string(record.Number),
		Title: record.Name, URL: publicURL.JoinPath("public/quote-request", record.ID).String(),
		Status: status, OriginalStatus: record.Status,
		PublishedAt: source.ParseDate(record.Published), UpdatedAt: source.ParseDate(record.Updated),
		Deadline: deadline,
	}
}

func (c *Connector) record(request requestRecord, items []item, files []attachment) entities.ProcurementCard {
	card := entities.ProcurementCard{
		ProcurementSummary:  c.summary(request),
		AttachmentsComplete: true,
		Currency:            "RUB", Kind: request.PurchaseType,
		Organizer:  entities.ProcurementParty{Name: request.Customer.Name, INN: request.Customer.INN},
		SmallFirms: request.Requirements.SmallBusiness,
		Price:      request.TotalPrice,
		Properties: map[string]string{
			"deliveryAddress": request.Delivery.Address, "deliveryMethod": request.Delivery.Method,
			"deliveryTerms": request.Delivery.Terms,
		},
	}
	if request.Requirements.StartMaximumPriceKnown {
		card.InitialPrice = card.Price
	}
	mapped := make([]entities.ProcurementItem, 0, len(items))
	for _, line := range items {
		mapped = append(mapped, entities.ProcurementItem{
			ID: line.ID, Name: line.Name, Quantity: line.Quantity, Unit: line.Okei.Name,
			OKPD2: line.OKPD2.Code, Description: line.Comment,
		})
	}
	if len(mapped) > 0 {
		card.Lots = []entities.ProcurementLot{{ID: request.ID, Subject: request.Name, Items: mapped, Price: card.Price}}
	}

	for _, file := range files {
		address, err := c.endpoint.Parse(file.URL)
		if err != nil || file.URL == "" {
			card.Files = append(card.Files, entities.ProcurementFile{ID: file.ID, Name: file.Name})
			continue
		}
		card.Files = append(card.Files, entities.ProcurementFile{ID: file.ID, Name: file.Name, URL: address.String()})
	}

	return card
}
