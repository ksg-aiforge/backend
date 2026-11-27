package b2bcenter

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"

	"golang.org/x/net/html"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source"
)

const (
	currencyRUB     = "RUB"
	positionsAction = "positions"
)

var amountPattern = regexp.MustCompile(`^\d+(?:[.,]\d+)?`)

// page is the part of a card that is the same in the classic and the market-next layouts.
type page struct {
	number         string
	kind           string
	title          string
	status         string
	organizer      string
	price          string
	currency       string
	address        string
	published      string
	deadline       string
	updated        string
	props          map[string]string
	lots           []entities.ProcurementLot
	noPositionsTab bool
}

func (c *Connector) Card(ctx context.Context, query source.CardQuery) (source.Card, error) {
	endpoint, err := c.cardURL(query.CardURL)
	if err != nil || !strings.HasSuffix(endpoint.Path, "-"+query.Key.ExternalID+"/") {
		return source.Card{}, errors.New("B2B-Center card URL does not match the requested procedure")
	}

	var result source.Card
	parsed, err := c.readNotice(ctx, &result, endpoint, query.Key.ExternalID)
	if err != nil {
		return result, err
	}
	if parsed.title == "" {
		parsed.title = query.Summary.Title
	}
	if parsed.title == "" {
		return result, errors.New("B2B-Center card title is missing")
	}
	lots, err := c.readCardLots(ctx, &result, endpoint, parsed)
	if err != nil {
		return result, err
	}

	summary := query.Summary
	summary.Key = query.Key
	summary.Number, summary.URL, summary.CardURL = parsed.number, endpoint.String(), endpoint.String()
	summary.Title = parsed.title
	summary.OriginalStatus = parsed.status
	summary.Status = normalizeStatus(parsed.status)
	if at := source.ParseMoscowDate(parsed.published); at != nil {
		summary.PublishedAt = at
	}
	if at := source.ParseMoscowDate(parsed.deadline); at != nil {
		summary.Deadline = at
	}
	if at := source.ParseMoscowDate(parsed.updated); at != nil {
		summary.UpdatedAt = at
	}
	if parsed.organizer != "" {
		summary.CustomerName = parsed.organizer
	}

	if parsed.price != "" {
		summary.InitialPrice = rublePrice(parsed.price, parsed.currency)
	}
	if summary.InitialPrice != nil {
		parsed.currency = currencyRUB
	}

	card := entities.ProcurementCard{
		ProcurementSummary: summary,
		// Documents are shown to registered users only, so "no public files" does not mean "no documents".
		// Incomplete attachments keep tenderHasTechSpec undefined instead of concluding that there is no spec.
		AttachmentsComplete: false,
		Kind:                parsed.kind,
		Organizer:           entities.ProcurementParty{Name: parsed.organizer},
		Currency:            parsed.currency,
		Price:               summary.InitialPrice,
		Lots:                lots,
		Properties:          parsed.props,
	}
	if parsed.price != "" {
		card.Properties["publishedPrice"] = parsed.price
	}
	if len(card.Lots) == 1 {
		card.Lots[0].Price = card.Price
	}
	for i := range card.Lots {
		lot := &card.Lots[i]
		if lot.ID == parsed.number && lot.Subject == "" {
			lot.Subject = parsed.title
		}
		if parsed.address != "" {
			lot.DeliveryPlaces = []string{parsed.address}
		}
	}
	result.Record = card

	return result, nil
}

func (c *Connector) readCardLots(
	ctx context.Context, result *source.Card, address *url.URL, parsed page,
) ([]entities.ProcurementLot, error) {

	positionsURL := *address
	if strings.HasPrefix(address.Path, marketNext) {
		positionsURL.Path += positionsAction + "/"
		return c.readNextLots(ctx, result, &positionsURL, parsed.number)
	}
	if isMarketResearch(address.Path) || parsed.noPositionsTab {
		parsed.props["publicPositions"] = "not_listed"
		return parsed.lots, nil
	}

	positionsURL.RawQuery = url.Values{"action": {positionsAction}}.Encode()
	items, err := c.readClassicPositions(ctx, result, &positionsURL)
	if err != nil || len(items) == 0 {
		return nil, err
	}
	return []entities.ProcurementLot{{ID: parsed.number, Items: items}}, nil
}

func (c *Connector) readNotice(
	ctx context.Context, card *source.Card, address *url.URL, id string,
) (page, error) {

	root, err := c.fetchHTML(ctx, card, address)
	if err != nil {
		return page{}, err
	}
	var parsed page
	switch {
	case strings.HasPrefix(address.Path, marketNext):
		parsed = parseNext(root)
	case isMarketResearch(address.Path):
		parsed = parseMarketResearch(root)
	default:
		parsed = parseClassic(root)
	}
	if parsed.number != id {
		return page{}, errors.New("B2B-Center card does not contain the requested procedure")
	}
	return parsed, nil
}

func isMarketResearch(addressPath string) bool {
	return strings.HasPrefix(path.Base(addressPath), "tenders-")
}

func (c *Connector) fetchHTML(ctx context.Context, card *source.Card, address *url.URL) (*html.Node, error) {
	raw, _, err := source.Fetch(ctx, c.client, source.HTTPRequest{Method: http.MethodGet, URL: address})
	card.Raw = append(card.Raw, raw)
	if err != nil {
		return nil, err
	}

	return source.ParseHTML(raw.Data)
}

// normalizeStatus maps the stage shown on the card. Unrecognized stages stay unknown rather than guessed.
func normalizeStatus(original string) entities.ProcurementStatus {
	text := strings.ReplaceAll(strings.Join(strings.Fields(strings.ToLower(original)), " "), "ё", "е")
	switch {
	case text == "":
		return entities.ProcurementStatusUnknown
	case text == "активно" || text == "прием заявок":
		return entities.ProcurementStatusOpen
	case strings.Contains(text, "заверш"), strings.Contains(text, "архив"), strings.Contains(text, "отмен"),
		strings.Contains(text, "закрыт"), strings.Contains(text, "рассмотрение"), strings.Contains(text, "итог"):

		return entities.ProcurementStatusClosed
	default:
		return entities.ProcurementStatusUnknown
	}
}

// parseAmount returns a decimal amount such as "493314.32", or "" when the page gives no price.
func parseAmount(value string) string {
	value = strings.Map(func(r rune) rune {
		if r == ' ' || r == ' ' || r == ' ' {
			return -1
		}
		return r
	}, value)
	match := amountPattern.FindString(value)

	return strings.ReplaceAll(match, ",", ".")
}

func rublePrice(text, currency string) *string {
	if currency != currencyRUB && currencyOf(text) != currencyRUB {
		return nil
	}
	amount := parseAmount(text)
	if amount == "" {
		return nil
	}
	return &amount
}

func currencyOf(text string) string {
	if strings.Contains(text, "₽") || strings.Contains(strings.ToLower(text), "руб") {
		return currencyRUB
	}

	return ""
}

// multilineText keeps line breaks, which the first-line title and the description rely on.
func multilineText(node *html.Node) string {
	var result strings.Builder
	var visit func(*html.Node)
	visit = func(n *html.Node) {
		switch {
		case n.Type == html.TextNode:
			result.WriteString(n.Data)
		case n.Type == html.ElementNode && n.Data == "br":
			result.WriteString("\n")
		}
		for child := n.FirstChild; child != nil; child = child.NextSibling {
			visit(child)
		}
	}
	visit(node)

	return result.String()
}
