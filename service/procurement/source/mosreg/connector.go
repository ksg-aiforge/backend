package mosreg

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
	ID         = "mosreg"
	DefaultURL = "https://api.market.mosreg.ru"
	active     = "15"
	pageSize   = 25
)

type Connector struct {
	client *http.Client
	api    *url.URL
	web    *url.URL
}

func New(client *http.Client, endpoint *url.URL) *Connector {
	web := *endpoint
	if web.Hostname() == "api.market.mosreg.ru" {
		web.Host = "market.mosreg.ru"
	}

	return &Connector{client: client, api: endpoint, web: &web}
}

func (c *Connector) Capabilities() source.Capabilities {
	return source.Capabilities{UnorderedPublication: true}
}

func (c *Connector) List(ctx context.Context, query source.ListQuery) (source.ListPage, error) {
	page, err := source.PageNumber(query.Cursor)
	if err != nil {
		return source.ListPage{}, err
	}
	dateFilter := ""
	if !query.PublishedSince.IsZero() {
		dateFilter = fmt.Sprintf(`,"filterDateFrom":%q`, query.PublishedSince.UTC().Format("2006-01-02T15:04:05.000Z"))
	}
	payload := fmt.Appendf(
		nil,
		`{"page":%d,"itemsPerPage":%d,"tradeState":"%s","sortingParams":[]%s}`,
		page,
		pageSize,
		active,
		dateFilter,
	)
	raw, _, err := source.Fetch(ctx, c.client, source.HTTPRequest{
		Method: http.MethodPost,
		URL:    c.api.JoinPath("api/Trade/GetTradesForParticipantOrAnonymous"),
		Body:   payload, Headers: c.headers(),
	})
	result := source.ListPage{Raw: raw.Data, MediaType: raw.MediaType}
	if err != nil {
		return result, err
	}

	var decoded struct {
		Items []trade `json:"invdata"`
		Page  *int    `json:"currpage"`
		Pages int     `json:"totalpages"`
		Total int     `json:"totalrecords"`
	}
	if err = json.Unmarshal(raw.Data, &decoded); err != nil || decoded.Items == nil || decoded.Page == nil {
		return result, errors.New("mosreg returned an invalid list")
	}
	if decoded.Total > 0 && (*decoded.Page != page || len(decoded.Items) == 0 || decoded.Pages < page) {
		return result, errors.New("mosreg returned an incomplete page")
	}
	for _, row := range decoded.Items {
		if row.ID == "" || row.Name == "" {
			return result, errors.New("mosreg returned a procurement without a number or title")
		}
		result.Observations = append(result.Observations, c.summary(row))
	}

	// The active list does not guarantee publication ordering.
	result.End = page >= decoded.Pages
	if !result.End {
		result.NextCursor = strconv.Itoa(page + 1)
	}

	return result, nil
}

func (c *Connector) Card(ctx context.Context, query source.CardQuery) (source.Card, error) {
	id := query.Key.ExternalID
	address := c.web.JoinPath("Trade/ViewTrade", url.PathEscape(id))
	raw, _, err := source.Fetch(ctx, c.client, source.HTTPRequest{Method: http.MethodGet, URL: address})
	result := source.Card{Raw: []source.RawResponse{raw}}
	if err != nil {
		return result, err
	}

	card, err := parseCard(raw.Data, query.Summary, query.Key)
	if err != nil {
		return result, err
	}
	docs, err := c.documents(ctx, id, &result)
	if err != nil {
		return result, err
	}
	card.Files = docs
	card.AttachmentsComplete = true
	result.Record = card

	return result, nil
}

func (c *Connector) documents(ctx context.Context, id string, card *source.Card) ([]entities.ProcurementFile, error) {
	raw, _, err := source.Fetch(ctx, c.client, source.HTTPRequest{
		Method:  http.MethodGet,
		URL:     c.api.JoinPath("api/Trade", url.PathEscape(id), "GetTradeDocuments"),
		Headers: c.headers(),
	})
	card.Raw = append(card.Raw, raw)
	if err != nil {
		return nil, err
	}

	var docs []document
	if err = json.Unmarshal(raw.Data, &docs); err != nil || docs == nil {
		return nil, errors.New("mosreg returned an invalid attachment list")
	}

	files := make([]entities.ProcurementFile, 0, len(docs))
	for _, doc := range docs {
		var fileURL string
		resolved, resolveErr := c.web.Parse(doc.URL)
		if resolveErr == nil && doc.URL != "" {
			fileURL = resolved.String()
		}
		files = append(files, entities.ProcurementFile{
			ID: doc.ID, Name: doc.Name, URL: fileURL, PublishedAt: localDate(doc.Published),
		})
	}

	return files, nil
}

func (c *Connector) Attachment(ctx context.Context, request source.AttachmentRequest) (source.AttachmentResult, error) {
	return source.Download(ctx, c.client, request)
}

func (c *Connector) headers() http.Header {
	return http.Header{"Xxx-Tenantid-Header": {"2"}, "Origin": {c.web.Scheme + "://" + c.web.Host}}
}

func (c *Connector) summary(row trade) entities.ProcurementSummary {
	id := string(row.ID)
	summary := entities.ProcurementSummary{
		Key: entities.ProcurementKey{Source: ID, ExternalID: id}, Number: id, Title: row.Name,
		URL:    c.web.JoinPath("Trade/ViewTrade", id).String(),
		Status: entities.ProcurementStatusOpen, OriginalStatus: row.StateName,
		UpdatedAt: localDate(row.Modified), PublishedAt: localDate(row.Published), Deadline: localDate(row.Deadline),
		CustomerName: row.Customer, SmallBusinessesOnly: row.SmallBusiness,
	}
	if row.Price != nil && row.Defined {
		price := row.Price.String()
		summary.InitialPrice = &price
	}

	return summary
}

func localDate(value string) *time.Time {
	if parsed := source.ParseDate(value); parsed != nil {
		return parsed
	}
	parsed, err := time.ParseInLocation("2006-01-02T15:04:05", value, time.FixedZone("MSK", 3*60*60))
	if err != nil {
		return nil
	}
	utc := parsed.UTC()

	return &utc
}

func parseCard(
	data []byte,
	summary entities.ProcurementSummary,
	key entities.ProcurementKey,
) (entities.ProcurementCard, error) {

	root, err := source.ParseHTML(data)
	if err != nil {
		return entities.ProcurementCard{}, err
	}

	for node := range source.Elements(root, "h4") {
		if !strings.Contains(source.Attr(node, "class"), "informationPurchase-h4") {
			continue
		}
		label := strings.Join(strings.Fields(source.NodeText(node)), " ")
		if strings.HasPrefix(label, "Закупка №"+key.ExternalID) {
			return buildCard(root, summary, key), nil
		}
	}

	return entities.ProcurementCard{}, errors.New("mosreg public card number does not match")
}

func buildCard(
	root *html.Node,
	summary entities.ProcurementSummary,
	key entities.ProcurementKey,
) entities.ProcurementCard {

	fields := cardFields(root)
	summary.Key = key
	summary.Number = key.ExternalID
	if fields["Наименование"] != "" {
		summary.Title = fields["Наименование"]
	}
	if end := localDate(fields["Дата окончания подачи предложений"]); end != nil {
		summary.Deadline = end
	}

	card := entities.ProcurementCard{
		ProcurementSummary: summary, Currency: "RUB", Price: summary.InitialPrice,
		SmallFirms: summary.SmallBusinessesOnly,
		Organizer:  entities.ProcurementParty{Name: summary.CustomerName, INN: fields["ИНН"]},
		Properties: fields,
	}
	var items []entities.ProcurementItem
	for node := range source.Elements(root, "div") {
		if !strings.Contains(source.Attr(node, "class"), "outputResults__oneResult-leftPart") {
			continue
		}
		row := cardFields(node)
		if name := row["Наименование товара, работ, услуг"]; name != "" {
			items = append(items, entities.ProcurementItem{
				Name: name, Description: row["Детализированное наименование"], OKPD2: row["Код ОКПД2"],
			})
		}
	}
	if len(items) > 0 {
		card.Lots = []entities.ProcurementLot{{ID: key.ExternalID, Subject: summary.Title, Items: items}}
	}

	return card
}

func cardFields(root *html.Node) map[string]string {
	result := make(map[string]string)
	for node := range source.Elements(root, "") {
		if node.FirstChild == nil || node.FirstChild.Type != html.TextNode || node.FirstChild != node.LastChild {
			continue
		}
		label := strings.TrimSpace(node.FirstChild.Data)
		if !strings.HasSuffix(label, ":") || len(label) > 128 {
			continue
		}
		for sibling := node.NextSibling; sibling != nil; sibling = sibling.NextSibling {
			if sibling.Type != html.TextNode && sibling.Type != html.ElementNode {
				continue
			}
			value := strings.Join(strings.Fields(source.NodeText(sibling)), " ")
			if value != "" {
				result[strings.TrimSuffix(label, ":")] = value
				break
			}
		}
	}

	return result
}
