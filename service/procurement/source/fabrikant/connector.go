package fabrikant

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/html"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source"
)

const (
	ID         = "fabrikant"
	DefaultURL = "https://44.fabrikant.ru"
)

type Connector struct {
	client    *http.Client
	eisClient *http.Client
	endpoint  *url.URL
}

func New(client *http.Client, endpoint *url.URL) *Connector {
	return &Connector{client: client, eisClient: newEISClient(client), endpoint: endpoint}
}

func (c *Connector) Capabilities() source.Capabilities {
	return source.Capabilities{PublishedNewestFirst: true}
}

func (c *Connector) List(ctx context.Context, query source.ListQuery) (source.ListPage, error) {
	page, err := source.PageNumber(query.Cursor)
	if err != nil {
		return source.ListPage{}, err
	}
	endpoint := c.listURL(query, page)
	raw, _, err := source.Fetch(ctx, c.client, source.HTTPRequest{Method: http.MethodGet, URL: endpoint})
	result := source.ListPage{Raw: raw.Data, MediaType: raw.MediaType}
	if err != nil {
		return result, err
	}

	root, err := source.ParseHTML(raw.Data)
	if err != nil {
		return result, err
	}
	if source.FirstClass(root, "mte-grid") == nil && source.FirstClass(root, "mte-grid-paginator") == nil {
		return result, errors.New("fabrikant registry markup is missing")
	}

	seen := make(map[string]bool)
	for row := range source.Elements(root, "tr") {
		summary := c.summary(row)
		if summary.Key.ExternalID == "" || seen[summary.Key.ExternalID] {
			continue
		}
		seen[summary.Key.ExternalID] = true
		result.Observations = append(result.Observations, summary)
	}
	if page == 1 && len(result.Observations) == 0 &&
		source.Text(source.FirstClass(root, "mte-grid-notfound")) == "Данных не найдено" {

		result.End = true
		return result, nil
	}
	result.End, err = pageBoundary(root, page)
	if err != nil {
		return result, err
	}
	if !result.End {
		result.NextCursor = strconv.Itoa(page + 1)
	}

	return result, nil
}

func (c *Connector) listURL(query source.ListQuery, page int) *url.URL {
	endpoint := c.endpoint.JoinPath("44/catalog/procedure")
	values := url.Values{
		"page": {strconv.Itoa(page)}, "lot_status_id[]": {"25", "103"},
		"order": {"publication_datetime"}, "dir": {"desc"},
	}
	moscow := time.FixedZone("MSK", 3*60*60)
	from := query.PublishedSince
	if query.Mode == entities.ProcurementPollIncremental && query.From.After(from) {
		from = query.From
	}
	if !from.IsZero() {
		values.Set("publication_datetime-from", from.In(moscow).Format("02.01.2006"))
	}
	if !query.To.IsZero() {
		values.Set("publication_datetime-to", query.To.In(moscow).Format("02.01.2006"))
	}
	endpoint.RawQuery = values.Encode()

	return endpoint
}

func (c *Connector) summary(row *html.Node) entities.ProcurementSummary {
	for link := range source.Elements(row, "a") {
		address, err := c.endpoint.Parse(source.Attr(link, "href"))
		if err != nil || address.Host != c.endpoint.Host || !strings.HasPrefix(address.Path, "/44/procedure/") {
			continue
		}
		address.RawQuery = ""
		address.Fragment = ""
		number := path.Base(address.Path)
		summary := entities.ProcurementSummary{
			Key: entities.ProcurementKey{Source: ID, ExternalID: number}, Number: number,
			Title: source.Text(link), URL: address.String(), Status: entities.ProcurementStatusUnknown,
			PublishedAt:  publicationDate(source.FirstClass(row, "row-publication_datetime")),
			Deadline:     publicationDate(source.FirstClass(row, "row-request_end_give_datetime")),
			InitialPrice: parsePrice(source.Text(source.FirstClass(row, "row-contract_start_price"))),
			CustomerName: source.Text(source.FirstClass(row, "row-customer_name")),
		}
		setStatus(&summary, source.Text(source.FirstClass(row, "row-status")))
		return summary
	}

	return entities.ProcurementSummary{}
}

// parsePrice turns "58 410.18 RUB" into "58410.18"; zero or unreadable amounts yield nil.
func parsePrice(text string) *string {
	var digits strings.Builder
	for _, char := range strings.ReplaceAll(text, ",", ".") {
		if char >= '0' && char <= '9' || char == '.' || char == '-' {
			digits.WriteRune(char)
		}
	}
	amount, ok := new(big.Rat).SetString(digits.String())
	if !ok || amount.Sign() <= 0 {
		return nil
	}
	value := digits.String()

	return &value
}

func publicationDate(cell *html.Node) *time.Time {
	if cell == nil {
		return nil
	}
	value := source.Text(cell)
	zone := source.Text(source.FirstClass(cell, "tz"))
	published := source.ParseMoscowDate(strings.TrimSpace(strings.TrimSuffix(value, zone)))
	if published == nil || zone == "" {
		return published
	}
	if !strings.HasPrefix(zone, "(MSK") || !strings.HasSuffix(zone, ")") {
		return nil
	}
	offset, err := time.Parse("-07:00", zone[len("(MSK"):len(zone)-1])
	if err != nil {
		return nil
	}
	_, seconds := offset.Zone()
	utc := published.Add(-time.Duration(seconds) * time.Second)
	return &utc
}

func setStatus(summary *entities.ProcurementSummary, raw string) {
	if raw == "" {
		return
	}
	summary.OriginalStatus = raw
	switch strings.ReplaceAll(strings.ToLower(raw), "ё", "е") {
	case "прием заявок", "прием предложений", "прием цп":
		summary.Status = entities.ProcurementStatusOpen
	case "завершена", "работа комиссии", "подведение итогов", "заключение контракта":
		summary.Status = entities.ProcurementStatusClosed
	default:
		summary.Status = entities.ProcurementStatusUnknown
	}
}

func pageBoundary(root *html.Node, current int) (bool, error) {
	pager := source.FirstClass(root, "mte-grid-paginator")
	if pager == nil {
		pager = source.FirstClass(root, "pagination")
	}
	if pager == nil {
		return false, errors.New("fabrikant pagination is missing")
	}
	active := source.FirstClass(pager, "active")
	reported, err := strconv.Atoi(source.Text(active))
	if err != nil || reported != current {
		return false, errors.New("fabrikant returned a different page")
	}

	for marker := range source.Elements(pager, "li") {
		if source.Text(marker) == "→" && source.HasClass(marker, "disabled") {
			return true, nil
		}
	}
	for link := range source.Elements(pager, "a") {
		parsed, parseErr := url.Parse(source.Attr(link, "href"))
		if parseErr != nil {
			continue
		}
		if number, numberErr := strconv.Atoi(parsed.Query().Get("page")); numberErr == nil && number == current+1 {
			return false, nil
		}
	}

	return false, errors.New("fabrikant pagination has no validated next or last page")
}

func (c *Connector) Card(ctx context.Context, query source.CardQuery) (source.Card, error) {
	address, err := c.endpoint.Parse(query.URL)
	if err != nil || address.Host != c.endpoint.Host || path.Base(address.Path) != query.Key.ExternalID ||
		!strings.HasPrefix(address.Path, "/44/procedure/") {

		return source.Card{}, errors.New("invalid fabrikant card URL")
	}
	raw, _, err := source.Fetch(ctx, c.client, source.HTTPRequest{Method: http.MethodGet, URL: address})
	result := source.Card{Raw: []source.RawResponse{raw}}
	if err != nil {
		return result, err
	}
	root, err := source.ParseHTML(raw.Data)
	if err != nil {
		return result, err
	}
	record, docsURL, err := parseCard(root, query, address)
	if err != nil {
		return result, err
	}

	if docsURL != nil {
		files, loadErr := c.documents(ctx, docsURL, &result)
		if loadErr != nil {
			return result, loadErr
		}
		record.Files = files
	}
	record.AttachmentsComplete = true
	result.Record = record

	return result, nil
}

func (c *Connector) Attachment(ctx context.Context, request source.AttachmentRequest) (source.AttachmentResult, error) {
	address, err := url.Parse(request.File.URL)
	if err == nil && strings.EqualFold(address.Hostname(), eisHost) {
		return source.Download(ctx, c.eisClient, request)
	}

	return source.Download(ctx, c.client, request)
}

func parseCard(
	root *html.Node, query source.CardQuery, address *url.URL,
) (entities.ProcurementCard, *url.URL, error) {

	record := entities.ProcurementCard{ProcurementSummary: query.Summary}
	record.Key = query.Key
	record.Number, record.URL = query.Key.ExternalID, address.String()
	record.Currency = "RUB"
	for title := range source.Elements(root, "h1") {
		text := source.Text(title)
		if text != "" && record.Title == "" {
			record.Title = text
		}
		break
	}
	if record.Title == "" {
		return record, nil, errors.New("fabrikant card title is missing")
	}
	setStatus(&record.ProcurementSummary, currentStage(root))
	for node := range source.Elements(root, "time") {
		if date := source.ParseMoscowDate(source.Attr(node, "datetime")); date != nil && record.Deadline == nil {
			record.Deadline = date
		}
	}
	applyCardFields(&record, root)
	for link := range source.Elements(root, "a") {
		ref := source.Attr(link, "href")
		if strings.HasSuffix(ref, "/documentation") && strings.Contains(ref, query.Key.ExternalID) {
			documentURL, err := address.Parse(ref)
			if err == nil && documentURL.Host == address.Host {
				return record, documentURL, nil
			}
		}
	}

	return record, nil, nil
}

const (
	fieldTitle    = "Наименование закупки"
	fieldMethod   = "Способ определения поставщика"
	fieldPrice    = "Начальная (максимальная) цена"
	fieldDeadline = "Дата и время окончания срока подачи заявок"
	fieldOrg      = "Наименование организации"
	fieldIKZ      = "Идентификационный код закупки"
	genericTitle  = "Сведения о закупке"
	ikzLength     = 36
	// personal data of a responsible officer is never copied into card properties.
	fieldContact = "Ответственный сотрудник"
)

var cardZone = regexp.MustCompile(`\((?:МСК|MSK)([+-]\d{2}:\d{2})\)`)

// cardFields reads the label/value pairs of the current card markup.
func cardFields(root *html.Node) map[string]string {
	fields := make(map[string]string)
	for node := range source.Elements(root, "") {
		if source.Attr(node, "data-slot") != "field-root" {
			continue
		}
		name := fieldLabel(node)
		value := strings.TrimSpace(strings.TrimPrefix(source.Text(node), name))
		if _, exists := fields[name]; name == "" || value == "" || name == fieldContact || exists {
			continue
		}
		fields[name] = value
	}

	return fields
}

func fieldLabel(root *html.Node) string {
	for child := range source.Elements(root, "label") {
		if source.Attr(child, "data-slot") == "field-label" {
			return source.Text(child)
		}
	}

	return ""
}

// applyCardFields copies the card fields and the ОКПД2 class encoded in the IKZ into the record.
func applyCardFields(record *entities.ProcurementCard, root *html.Node) {
	fields := cardFields(root)
	ikz := cardIKZ(root)
	if len(fields) > 0 || ikz != "" {
		record.Properties = make(map[string]string, len(fields)+2)
	}
	for name, value := range fields {
		record.Properties[name] = value
	}
	if ikz != "" {
		record.Properties["ikz"] = ikz
		if class := ikzOKPD2Class(ikz); class != "" {
			record.Properties["okpd2Class"] = class
		}
	}

	applyMainFields(record, fields)
}

func applyMainFields(record *entities.ProcurementCard, fields map[string]string) {
	title := fields[fieldTitle]
	if title != "" && (record.Title == "" || strings.HasPrefix(record.Title, genericTitle)) {
		record.Title = title
	}
	if method := fields[fieldMethod]; method != "" {
		record.Kind = method
	}
	if price := parsePrice(fields[fieldPrice]); price != nil {
		record.Price, record.InitialPrice = price, price
	}
	if deadline := cardDate(fields[fieldDeadline]); deadline != nil {
		record.Deadline = deadline
	}
	if org := fields[fieldOrg]; org != "" {
		name, inn, _ := strings.Cut(org, "•")
		record.Organizer.Name = strings.TrimSpace(name)
		record.Organizer.INN = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(inn), "ИНН"))
	}
}

// cardDate parses "07.12.2026 • 09:00 (МСК+00:00)" where the offset is relative to Moscow time.
func cardDate(value string) *time.Time {
	value = strings.ReplaceAll(value, "•", " ")
	zone := cardZone.FindStringSubmatch(value)
	if zone == nil {
		return nil
	}
	moment := source.ParseMoscowDate(strings.TrimSpace(cardZone.ReplaceAllString(value, "")))
	offset, err := time.Parse("-07:00", zone[1])
	if moment == nil || err != nil {
		return nil
	}
	_, seconds := offset.Zone()
	utc := moment.Add(-time.Duration(seconds) * time.Second)

	return &utc
}

// cardIKZ finds the IKZ, which the page renders as a label followed by a plain span.
func cardIKZ(root *html.Node) string {
	for label := range source.Elements(root, "div") {
		if source.Attr(label, "data-slot") != "text" || source.Text(label) != fieldIKZ {
			continue
		}
		for sibling := label.NextSibling; sibling != nil; sibling = sibling.NextSibling {
			if sibling.Type != html.ElementNode {
				continue
			}
			ikz := source.Text(sibling)
			if len(ikz) != ikzLength || strings.Trim(ikz, "0123456789") != "" {
				return ""
			}

			return ikz
		}
	}

	return ""
}

// ikzOKPD2Class returns "62.02" for an IKZ with positions 30-33 "6202"; "0000" means several classes.
func ikzOKPD2Class(ikz string) string {
	code := ikz[29:33]
	if code == "0000" {
		return ""
	}

	return code[:2] + "." + code[2:]
}

func currentStage(root *html.Node) string {
	for heading := range source.Elements(root, "h2") {
		if heading.Parent == nil || source.Text(heading) != "Этапы процедуры" {
			continue
		}
		for badge := range source.Elements(heading.Parent, "span") {
			if source.Attr(badge, "data-slot") == "badge" {
				return source.Text(badge)
			}
		}
	}
	return ""
}

func (c *Connector) documents(
	ctx context.Context, address *url.URL, card *source.Card,
) ([]entities.ProcurementFile, error) {

	raw, _, err := source.Fetch(ctx, c.client, source.HTTPRequest{Method: http.MethodGet, URL: address})
	card.Raw = append(card.Raw, raw)
	if err != nil {
		return nil, err
	}
	root, err := source.ParseHTML(raw.Data)
	if err != nil {
		return nil, fmt.Errorf("reading fabrikant documents: %w", err)
	}

	seen := make(map[string]bool)
	var files []entities.ProcurementFile
	for link := range source.Elements(root, "a") {
		ref := source.Attr(link, "href")
		if !strings.Contains(ref, "/file/download/") || seen[ref] {
			continue
		}
		parsed, parseErr := address.Parse(ref)
		if parseErr != nil {
			continue
		}
		seen[ref] = true
		files = append(
			files,
			entities.ProcurementFile{ID: path.Base(parsed.Path), Name: source.Text(link), URL: parsed.String()},
		)
	}

	return files, nil
}
