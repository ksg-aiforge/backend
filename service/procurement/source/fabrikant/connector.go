package fabrikant

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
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
	log       *slog.Logger
}

func New(client *http.Client, endpoint *url.URL) *Connector {
	return &Connector{client: client, eisClient: newEISClient(client), endpoint: endpoint, log: slog.Default()}
}

func (c *Connector) Capabilities() source.Capabilities {
	return source.Capabilities{PublishedNewestFirst: true}
}

const (
	registryPageSize = 10
	registryMaxPages = 100
	registryMaxRows  = registryPageSize * registryMaxPages
	// the registry total can grow while a day is being read, so the ascending tail is read with some margin.
	ascendingMargin = 2
	dayLayout       = "2006-01-02"
	dirDesc         = "desc"
	dirAsc          = "asc"
)

var (
	registryTotal = regexp.MustCompile(`Всего:\s*([\d\s]+)`)
)

// cursor is either a plain page number of the whole window (day is empty) or a position inside a one-day window.
type cursor struct {
	day  string
	dir  string
	page int
}

func moscow() *time.Location {
	return time.FixedZone("MSK", 3*60*60)
}

func parseCursor(raw string) (cursor, error) {
	parts := strings.Split(raw, "|")
	if len(parts) == 1 {
		page, err := source.PageNumber(raw)
		return cursor{page: page, dir: dirDesc}, err
	}
	page, err := strconv.Atoi(parts[len(parts)-1])
	_, dayErr := time.ParseInLocation(dayLayout, parts[0], moscow())
	if len(parts) != 3 || err != nil || dayErr != nil || page < 1 || page > registryMaxPages ||
		(parts[1] != dirDesc && parts[1] != dirAsc) {

		return cursor{}, errors.New("invalid fabrikant cursor")
	}

	return cursor{day: parts[0], dir: parts[1], page: page}, nil
}

func (k cursor) String() string {
	if k.day == "" {
		return strconv.Itoa(k.page)
	}

	return fmt.Sprintf("%s|%s|%d", k.day, k.dir, k.page)
}

func (c *Connector) List(ctx context.Context, query source.ListQuery) (source.ListPage, error) {
	position, err := parseCursor(query.Cursor)
	if err != nil {
		return source.ListPage{}, err
	}
	var endpoint *url.URL
	if position.day == "" {
		endpoint = c.listURL(query, position.page)
	} else {
		endpoint = c.registryURL(dayParam(position.day), dayParam(position.day), position.dir, position.page)
	}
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
	empty := position.page == 1 && len(result.Observations) == 0 &&
		source.Text(source.FirstClass(root, "mte-grid-notfound")) == "Данных не найдено"
	if position.day != "" {
		return c.dayPage(ctx, query, position, root, result, empty)
	}
	if empty {
		result.End = true
		return result, nil
	}
	// The registry shows at most registryMaxRows rows per window, so a larger window is read day by day.
	if first, ok := c.firstDay(query); ok && position.page == 1 && c.total(ctx, root) > registryMaxRows {
		// The day-by-day read starts with the newest day again, so this page is not handed out twice;
		// the raw page is still stored.
		result.Observations = nil
		result.NextCursor = cursor{day: first, dir: dirDesc, page: 1}.String()
		return result, nil
	}
	result.End, err = pageBoundary(root, position.page)
	if err != nil {
		return result, err
	}
	if !result.End {
		result.NextCursor = cursor{page: position.page + 1}.String()
	}

	return result, nil
}

// dayPage decides where to continue after a page of a one-day window: the next page, the tail of a day
// with more than registryMaxRows rows, the previous day, or the end of the window.
//
// The tail (the oldest rows of the day) is read through the ascending order, from its last page down to the
// first, with the rows of each page reversed, and the rows the descending pages already returned are dropped.
// The poll therefore stays newest-first without repeats. The manager turns its newest-first early stop off
// for good at the first row newer than the previous one, which would make the oldest day of the window be
// read to the end; a repeat or an out-of-order row is exactly such a row.
func (c *Connector) dayPage(
	ctx context.Context, query source.ListQuery, position cursor, root *html.Node, result source.ListPage, empty bool,
) (source.ListPage, error) {

	total, hasTotal := totalRows(root)
	finished := empty
	if !empty && !hasTotal && position.dir == dirDesc && position.page >= registryMaxPages {
		c.log.WarnContext(ctx, "fabrikant registry day has no readable total, its older rows may be missed",
			slog.String("day", position.day))
	}
	if !empty {
		last, err := pageBoundary(root, position.page)
		if err != nil {
			return result, err
		}
		finished = last || position.page >= registryMaxPages
		if position.dir == dirAsc {
			finished = position.page <= 1
			result.Observations = ascendingTail(result.Observations, position.page, total)
		}
	}
	switch {
	case !finished && position.dir == dirAsc:
		result.NextCursor = cursor{day: position.day, dir: dirAsc, page: position.page - 1}.String()
	case !finished:
		result.NextCursor = cursor{day: position.day, dir: dirDesc, page: position.page + 1}.String()
	case position.dir == dirDesc && total > registryMaxRows:
		if total > 2*registryMaxRows {
			c.log.WarnContext(ctx, "fabrikant day has more rows than the registry can show",
				slog.String("day", position.day), slog.Int("total", total), slog.Int("reachable", 2*registryMaxRows))
		}
		result.NextCursor = cursor{day: position.day, dir: dirAsc, page: ascendingPages(total)}.String()
	default:
		previous, ok := c.previousDay(query, position.day)
		if !ok {
			result.End = true
			return result, nil
		}
		result.NextCursor = cursor{day: previous, dir: dirDesc, page: 1}.String()
	}

	return result, nil
}

// ascendingTail drops the rows of an ascending page that the first registryMaxRows descending rows already
// returned and puts the rest in newest-first order. A growing total only moves old rows further away from the
// newest end, so every dropped row has been returned before.
func ascendingTail(rows []entities.ProcurementSummary, page, total int) []entities.ProcurementSummary {
	keep := min(max(total-registryMaxRows-(page-1)*registryPageSize, 0), len(rows))
	rows = slices.Clone(rows[:keep])
	slices.Reverse(rows)

	return rows
}

// ascendingPages is the number of ascending pages that hold the rows the descending pages cannot reach.
func ascendingPages(total int) int {
	pages := (total-registryMaxRows+registryPageSize-1)/registryPageSize + ascendingMargin
	return min(max(pages, 1), registryMaxPages)
}

// total reads "Всего: N"; when the registry page has no readable total the poll behaves as if it was small,
// so the problem is only logged.
func (c *Connector) total(ctx context.Context, root *html.Node) int {
	total, ok := totalRows(root)
	if !ok {
		c.log.WarnContext(ctx, "fabrikant registry page has no readable total, large windows will not be sliced")
	}

	return total
}

func totalRows(root *html.Node) (int, bool) {
	for node := range source.Elements(root, "span") {
		if !source.HasClass(node, "input-group-addon") {
			continue
		}
		if match := registryTotal.FindStringSubmatch(source.Text(node)); match != nil {
			total, err := strconv.Atoi(strings.Join(strings.Fields(match[1]), ""))
			if err == nil {
				return total, true
			}
		}
	}

	return 0, false
}

// lowerBound is the oldest publication moment the poll needs, as in listURL.
func lowerBound(query source.ListQuery) time.Time {
	from := query.PublishedSince
	if query.Mode == entities.ProcurementPollIncremental && query.From.After(from) {
		from = query.From
	}

	return from
}

// firstDay is the newest day of the poll; slicing needs both bounds of the window.
func (c *Connector) firstDay(query source.ListQuery) (string, bool) {
	from := lowerBound(query)
	if from.IsZero() || query.To.IsZero() || query.To.In(moscow()).Before(from.In(moscow())) {
		return "", false
	}

	return query.To.In(moscow()).Format(dayLayout), true
}

// previousDay returns the day before the given one, or false when the given day is the oldest of the poll.
func (c *Connector) previousDay(query source.ListQuery, day string) (string, bool) {
	current, err := time.ParseInLocation(dayLayout, day, moscow())
	from := lowerBound(query).In(moscow())
	oldest := time.Date(from.Year(), from.Month(), from.Day(), 0, 0, 0, 0, moscow())
	if err != nil || !current.After(oldest) {
		return "", false
	}

	return current.AddDate(0, 0, -1).Format(dayLayout), true
}

func dayParam(day string) string {
	parsed, err := time.ParseInLocation(dayLayout, day, moscow())
	if err != nil {
		return ""
	}

	return parsed.Format("02.01.2006")
}

func (c *Connector) listURL(query source.ListQuery, page int) *url.URL {
	var from, to string
	if bound := lowerBound(query); !bound.IsZero() {
		from = bound.In(moscow()).Format("02.01.2006")
	}
	if !query.To.IsZero() {
		to = query.To.In(moscow()).Format("02.01.2006")
	}

	return c.registryURL(from, to, dirDesc, page)
}

func (c *Connector) registryURL(from, to, dir string, page int) *url.URL {
	endpoint := c.endpoint.JoinPath("44/catalog/procedure")
	values := url.Values{
		"page": {strconv.Itoa(page)}, "lot_status_id[]": {"25", "103"},
		"order": {"publication_datetime"}, "dir": {dir},
	}
	if from != "" {
		values.Set("publication_datetime-from", from)
	}
	if to != "" {
		values.Set("publication_datetime-to", to)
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

var firstNumber = regexp.MustCompile(`\d[\d ]*(?:[.,]\d+)?`)

// parsePrice turns "58 410.18 RUB (НДС 20%)" into "58410.18": only the first number counts.
// Zero or unreadable amounts yield nil.
func parsePrice(text string) *string {
	normalized := strings.Join(strings.Fields(text), " ")
	number := firstNumber.FindString(normalized)
	value := strings.ReplaceAll(strings.ReplaceAll(number, " ", ""), ",", ".")
	amount, ok := new(big.Rat).SetString(value)
	if !ok || amount.Sign() <= 0 {
		return nil
	}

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
	fieldCurrency = "Валюта"
	ikzLength     = 36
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
		if _, exists := fields[name]; name == "" || value == "" || exists {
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

// applyCardFields copies the main card fields into the record. Only a fixed set of properties is
// kept (never contacts or other free-form pairs): ikz, okpd2Class, method and currency.
func applyCardFields(record *entities.ProcurementCard, root *html.Node) {
	fields := cardFields(root)
	ikz := cardIKZ(root)
	properties := make(map[string]string, 4)
	if method := fields[fieldMethod]; method != "" {
		properties["method"] = method
	}
	if currency := fields[fieldCurrency]; currency != "" {
		properties["currency"] = currency
	}
	if len(properties) > 0 || ikz != "" {
		record.Properties = properties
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
