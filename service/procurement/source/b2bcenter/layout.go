package b2bcenter

import (
	"regexp"
	"strings"

	"golang.org/x/net/html"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source"
)

var quantityPattern = regexp.MustCompile(`^\d+(?:[.,]\d+)?$`)

var numberPattern = regexp.MustCompile(`^(.*?)\s*№\s*(\d+)`)

// parseClassic reads the /market/<slug>/tender-<id>/ notice page. Only fields present in the markup are returned.
func parseClassic(root *html.Node) page {
	result := page{props: make(map[string]string)}
	for h1 := range source.Elements(root, "h1") {
		for child := h1.FirstChild; child != nil; child = child.NextSibling {
			if child.Type != html.TextNode {
				continue
			}
			if match := numberPattern.FindStringSubmatch(strings.Join(strings.Fields(child.Data), " ")); match != nil {
				result.kind, result.number = match[1], match[2]
			}
		}
		break
	}
	for node := range source.Elements(root, "div") {
		if source.HasClass(node, "expandable-text") && source.HasClass(node, "full") {
			description := strings.TrimSpace(multilineText(node))
			result.title = firstLine(description)
			if description != "" {
				result.props["description"] = description
			}
			break
		}
	}

	for row := range source.Elements(root, "tr") {
		var cells []*html.Node
		for cell := range source.Elements(row, "td") {
			cells = append(cells, cell)
		}
		if len(cells) < 2 || !source.HasClass(cells[0], "fname") {
			continue
		}
		label := strings.TrimSpace(strings.TrimSuffix(source.Text(cells[0]), ":"))
		value := source.Text(cells[1])
		switch label {
		case "Общая стоимость закупки":
			result.price = value
		case "Вид валюты":
			result.currency = currencyOf(value)
		case "Дата публикации":
			result.published = value
		case "Дата окончания подачи заявок":
			result.deadline = value
		case "Дата последнего редактирования":
			result.updated = value
		case "Организатор":
			result.organizer = value
		case "Адрес места поставки товара, проведения работ или оказания услуг":
			result.address = value
		case "Условия оплаты":
			result.props["paymentTerms"] = value
		case "Условия поставки":
			result.props["deliveryTerms"] = value
		case "Тег":
			result.props["tag"] = value
		}
	}

	const statusLabel = "Статус объявления:"
	for cell := range source.Elements(root, "td") {
		if text := source.Text(cell); strings.HasPrefix(text, statusLabel) {
			result.status = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(text, statusLabel), "."))
			break
		}
	}

	return result
}

func parsePositionsClassic(root *html.Node) []entities.ProcurementItem {
	var items []entities.ProcurementItem
	for table := range source.Elements(root, "table") {
		if source.Attr(table, "id") != "positions-table" {
			continue
		}
		for row := range source.Elements(table, "tr") {
			var cells []string
			for cell := range source.Elements(row, "td") {
				cells = append(cells, source.Text(cell))
			}
			if source.HasClass(row, "thead") || len(cells) < 4 || cells[1] == "" {
				continue
			}
			items = append(items, entities.ProcurementItem{
				ID: cells[0], Name: cells[1], Quantity: quantity(cells[2]), Unit: cells[3],
			})
		}
	}

	return items
}

// parseNext reads the /app/market-next/ page, which is server-rendered with stable data-xid markers.
func parseNext(root *html.Node) page {
	result := page{props: make(map[string]string)}
	if h1 := firstElement(root, func(n *html.Node) bool { return source.HasClass(n, "trade-header-title") }); h1 != nil {
		result.title = source.Text(h1)
	}
	if id := byXID(root, "trade-id"); id != nil {
		if match := numberPattern.FindStringSubmatch(source.Text(id)); match != nil {
			result.number = match[2]
		}
	}
	if step := firstElement(root, func(n *html.Node) bool { return source.HasClass(n, "cds-steps__item--current") }); step != nil {
		result.status = source.Text(source.FirstClass(step, "cds-steps__item-title"))
	}
	if link := byXID(root, "organizer-information-firm-link"); link != nil {
		result.organizer = source.Text(link)
	}
	if price := byXID(root, "total-positions-price-text"); price != nil {
		result.price = source.Text(price)
		result.currency = currencyOf(result.price)
	}
	if section := byXID(root, "delivery-widget-delivery-address"); section != nil {
		for paragraph := range source.Elements(section, "p") {
			result.address = source.Text(paragraph)
			break
		}
	}

	labels := make(map[string]string)
	for node := range source.Elements(root, "div") {
		var children []*html.Node
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			if child.Type == html.ElementNode {
				children = append(children, child)
			}
		}
		if len(children) != 2 || children[0].Data != "div" || children[1].Data != "div" {
			continue
		}
		label := source.Text(children[0])
		if _, seen := labels[label]; !seen {
			labels[label] = source.Text(children[1])
		}
	}
	result.published = datePart(labels["Опубликована"])
	result.deadline = datePart(labels["Окончание приёма заявок"])

	return result
}

func parsePositionsNext(root *html.Node) []entities.ProcurementItem {
	var items []entities.ProcurementItem
	for row := range source.Elements(root, "tr") {
		key := source.Attr(row, "data-row-key")
		if !strings.HasPrefix(key, "position:") {
			continue
		}
		cells := make(map[string]string)
		for cell := range source.Elements(row, "td") {
			cells[source.Attr(cell, "data-xid")] = source.Text(cell)
		}
		if cells["subject"] == "" {
			continue
		}
		items = append(items, entities.ProcurementItem{
			ID: strings.TrimPrefix(key, "position:"), Name: cells["subject"],
			Quantity: quantity(cells["quantity"]), Unit: cells["units"],
		})
	}

	return items
}

// datePart drops the ", по МСК" suffix of market-next dates; all site dates are Moscow time.
func datePart(value string) string {
	date, _, _ := strings.Cut(value, ",")

	return strings.TrimSpace(date)
}

func quantity(value string) *string {
	value = strings.Join(strings.Fields(value), "")
	if !quantityPattern.MatchString(value) {
		return nil
	}

	return &value
}

func byXID(root *html.Node, xid string) *html.Node {
	return firstElement(root, func(n *html.Node) bool { return source.Attr(n, "data-xid") == xid })
}

func firstElement(root *html.Node, match func(*html.Node) bool) *html.Node {
	for node := range source.Elements(root, "") {
		if match(node) {
			return node
		}
	}

	return nil
}
