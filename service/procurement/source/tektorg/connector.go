package tektorg

import (
	"bytes"
	"context"
	"encoding/xml"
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
	ID            = "tektorg"
	DefaultURL    = "https://api.tektorg.ru/procedures/soap"
	pageSize      = 25
	sectionMarket = "market"
	mediaType     = "text/xml"
	namespace     = "https://api.tektorg.ru/procedures/soap"
)

type Connector struct {
	client   *http.Client
	endpoint *url.URL
}

func New(client *http.Client, endpoint *url.URL) *Connector {
	return &Connector{client: client, endpoint: endpoint}
}

func (c *Connector) Capabilities() source.Capabilities {
	return source.Capabilities{UpdatesKnownRecords: true, PublishedNewestFirst: true}
}

func (c *Connector) List(ctx context.Context, query source.ListQuery) (source.ListPage, error) {
	page := 1
	if query.Cursor != "" {
		parsed, err := strconv.Atoi(query.Cursor)
		if err != nil || parsed < 1 {
			return source.ListPage{}, errors.New("invalid TEK-Torg page")
		}
		page = parsed
	}

	filter := request{Section: sectionMarket, Page: page, Limit: pageSize}
	const soapDate = "2006-01-02T15:04:05-07:00"
	if query.Mode != entities.ProcurementPollIncremental && !query.PublishedSince.IsZero() {
		filter.StartDate = query.PublishedSince.In(time.FixedZone("MSK", 3*60*60)).Format(soapDate)
	}
	filter.Sort = &procedureSort{Field: "datePublished", Operator: "desc"}
	if !query.To.IsZero() {
		filter.EndUpdate = query.To.UTC().Format(soapDate)
	}
	if query.Mode == entities.ProcurementPollIncremental {
		if !query.From.IsZero() {
			filter.StartUpdate = query.From.UTC().Format(soapDate)
		}
	}

	response, raw, err := c.procedures(ctx, filter)
	result := source.ListPage{Raw: raw, MediaType: mediaType}
	if err != nil {
		return result, err
	}
	if err = response.checkPage(page); err != nil {
		return result, err
	}

	for _, procedure := range response.Procedures {
		summary, mapErr := procedure.summary()
		if mapErr != nil {
			return result, mapErr
		}
		result.Observations = append(result.Observations, summary)
	}
	result.End = response.TotalPages <= page
	if !result.End {
		result.NextCursor = strconv.Itoa(page + 1)
	}

	return result, nil
}

func (c *Connector) Card(ctx context.Context, query source.CardQuery) (source.Card, error) {
	res, raw, err := c.procedures(ctx, request{
		Section: sectionMarket, Number: query.Key.ExternalID, Page: 1, Limit: 1,
	})
	card := source.Card{Raw: []source.RawResponse{{Data: raw, MediaType: mediaType}}}
	if err != nil {
		return card, err
	}
	if err = res.checkPage(1); err != nil {
		return card, err
	}
	if len(res.Procedures) == 0 {
		return card, &source.HTTPError{Status: http.StatusNotFound}
	}

	procedure := res.Procedures[0]
	if strings.TrimSpace(procedure.Number) != query.Key.ExternalID {
		return card, errors.New("TEK-Torg returned a different procedure")
	}
	card.Record, err = procedure.record()

	return card, err
}

func (c *Connector) Attachment(
	ctx context.Context, req source.AttachmentRequest,
) (source.AttachmentResult, error) {

	return source.Download(ctx, c.client, req)
}

type request struct {
	StartDate   string         `xml:"startDate,omitempty"`
	Sort        *procedureSort `xml:"sort,omitempty"`
	StartUpdate string         `xml:"startUpdateAt,omitempty"`
	EndUpdate   string         `xml:"endUpdateAt,omitempty"`
	Section     string         `xml:"sectionCode"`
	Number      string         `xml:"registryNumber,omitempty"`
	Limit       int            `xml:"limitPage"`
	Page        int            `xml:"page"`
}

type procedureSort struct {
	Field    string `xml:"field"`
	Operator string `xml:"operator"`
}

func (c *Connector) procedures(ctx context.Context, filter request) (response, []byte, error) {
	payload, err := xml.Marshal(struct {
		XMLName xml.Name `xml:"soapenv:Envelope"`
		SOAP    string   `xml:"xmlns:soapenv,attr"`
		API     string   `xml:"xmlns:soap,attr"`
		Filter  request  `xml:"soapenv:Body>soap:procedures>soap:exportRequestType"`
	}{
		SOAP:   "http://schemas.xmlsoap.org/soap/envelope/",
		API:    namespace,
		Filter: filter,
	})
	if err != nil {
		return response{}, nil, fmt.Errorf("encoding TEK-Torg request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint.String(), bytes.NewReader(payload))
	if err != nil {
		return response{}, nil, fmt.Errorf("creating TEK-Torg request: %w", err)
	}
	req.Header.Set("Content-Type", "text/xml; charset=UTF-8")
	req.Header.Set("SOAPAction", `"urn:procedures"`)

	httpRes, err := c.client.Do(req)
	if err != nil {
		return response{}, nil, fmt.Errorf("fetching TEK-Torg procedures: %w", err)
	}
	defer func() { _ = httpRes.Body.Close() }()

	if httpRes.StatusCode != http.StatusOK {
		return response{}, nil, source.ResponseError(httpRes)
	}

	body, err := source.ReadBody(httpRes.Body, 8<<20)
	if err != nil {
		return response{}, body, err
	}
	decoded, err := decodeResponse(body)

	return decoded, body, err
}
