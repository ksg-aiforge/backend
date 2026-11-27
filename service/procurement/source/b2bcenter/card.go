package b2bcenter

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/net/html"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source"
)

var (
	amountPattern = regexp.MustCompile(`^\d+(?:[.,]\d+)?`)
	totalPattern  = regexp.MustCompile(`Всего:\s*\d+\s+из\s+(\d+)`)
)

// page is the part of a card that is the same in the classic and the market-next layouts.
type page struct {
	number    string
	kind      string
	title     string
	status    string
	organizer string
	price     string
	currency  string
	address   string
	published string
	deadline  string
	updated   string
	props     map[string]string
}

func (c *Connector) Card(ctx context.Context, query source.CardQuery) (source.Card, error) {
	endpoint, err := c.cardURL(query.CardURL)
	if err != nil || !strings.HasSuffix(endpoint.Path, "-"+query.Key.ExternalID+"/") {
		return source.Card{}, errors.New("B2B-Center card URL does not match the requested procedure")
	}
	next := strings.HasPrefix(endpoint.Path, marketNext)
	positionsURL := *endpoint
	if next {
		positionsURL.Path += "positions/"
	} else {
		positionsURL.RawQuery = url.Values{"action": {"positions"}}.Encode()
	}

	var result source.Card
	notice, err := c.fetchHTML(ctx, &result, endpoint)
	if err != nil {
		return result, err
	}
	positionsRoot, err := c.fetchHTML(ctx, &result, &positionsURL)
	if err != nil {
		return result, err
	}

	parsed := parseClassic(notice)
	items := parsePositionsClassic(positionsRoot)
	total := 0
	if next {
		parsed = parseNext(notice)
		items = parsePositionsNext(positionsRoot)
		if match := totalPattern.FindStringSubmatch(source.Text(positionsRoot)); match != nil {
			total, _ = strconv.Atoi(match[1])
		}
	}
	if parsed.number != query.Key.ExternalID || parsed.title == "" {
		return result, errors.New("B2B-Center card does not contain the requested procedure")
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

	card := entities.ProcurementCard{
		ProcurementSummary: summary,
		// Documents are shown to registered users only, so "no public files" does not mean "no documents".
		// Incomplete attachments keep tenderHasTechSpec undefined instead of concluding that there is no spec.
		AttachmentsComplete: false,
		Kind:                parsed.kind,
		Organizer:           entities.ProcurementParty{Name: parsed.organizer},
		Currency:            parsed.currency,
		Properties:          parsed.props,
	}
	if amount := parseAmount(parsed.price); amount != "" {
		card.Price = &amount
	}
	if len(items) > 0 {
		lot := entities.ProcurementLot{ID: parsed.number, Subject: parsed.title, Items: items, Price: card.Price}
		if parsed.address != "" {
			lot.DeliveryPlaces = []string{parsed.address}
		}
		card.Lots = []entities.ProcurementLot{lot}
	}
	if total > len(items) {
		// The market-next positions table is paginated and only its first page is read. Card.Partial is not
		// set: the manager rejects partial cards of every source except clickmarket, so the gap is recorded here.
		card.Properties["positionsTotal"] = strconv.Itoa(total)
		card.Properties["positionsRead"] = strconv.Itoa(len(items))
	}
	result.Record = card

	return result, nil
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
	text := strings.ReplaceAll(strings.ToLower(original), "ё", "е")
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

func currencyOf(text string) string {
	if strings.Contains(text, "₽") || strings.Contains(strings.ToLower(text), "руб") {
		return "RUB"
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
