package b2bcenter

import (
	"net/url"
	"regexp"
	"strings"

	"golang.org/x/net/html"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source"
)

var quantityPattern = regexp.MustCompile(`^\d+(?:[.,]\d+)?$`)

var (
	numberPattern            = regexp.MustCompile(`^(.*?)\s*№\s*(\d+)`)
	marketResearchLotPattern = regexp.MustCompile(`^Лот\s*№\s*(\d+)\.\s*(.+)$`)
)

// parseClassic reads the /market/<slug>/tender-<id>/ notice page. Only fields present in the markup are returned.
func parseClassic(root *html.Node) page {
	result := page{props: make(map[string]string)}
	readClassicHeading(root, &result)
	for node := range source.Elements(root, "div") {
		if source.HasClass(node, "expandable-text") && !source.HasClass(node, "short") {
			description := strings.TrimSpace(multilineText(node))
			result.title = firstLine(description)
			if description != "" {
				result.props["description"] = description
			}
			break
		}
	}

	readClassicFields(root, &result)

	const statusLabel = "Статус объявления:"
	for cell := range source.Elements(root, "td") {
		if text := source.Text(cell); strings.HasPrefix(text, statusLabel) {
			result.status = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(text, statusLabel), "."))
			break
		}
	}

	result.noPositionsTab = classicNoticeWithoutPositions(root)

	return result
}

func readClassicHeading(root *html.Node, result *page) {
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
}

func readClassicFields(root *html.Node, result *page) {
	for row := range source.Elements(root, "tr") {
		cells := classicCells(row)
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
		case "Дата публикации", "Исследование объявлено":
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
		case "Требования к участникам", "Комплект документации", "Заявки", "В результатах исследования учитывается":
			result.props[label] = value
		case "Тег":
			result.props["tag"] = value
		}
	}
}

func classicNoticeWithoutPositions(root *html.Node) bool {
	navigation := source.FirstClass(root, "nav-pills")
	if navigation == nil || source.Text(source.FirstClass(navigation, "active")) != "Извещение" {
		return false
	}
	if strings.Contains(source.Text(navigation), "Закупочные позиции") {
		return false
	}
	for link := range source.Elements(navigation, "a") {
		address, err := url.Parse(source.Attr(link, "href"))
		if err != nil || address.Query().Get("action") == positionsAction {
			return false
		}
	}
	return true
}

func parseMarketResearch(root *html.Node) page {
	result := parseClassic(root)
	headline := firstElement(root, func(node *html.Node) bool {
		return source.Attr(node, "itemprop") == "headline" && source.HasClass(node, "h1")
	})
	if headline == nil {
		return result
	}
	if match := numberPattern.FindStringSubmatch(source.Text(headline)); match != nil {
		result.kind, result.number = match[1], match[2]
		result.title = source.Text(source.FirstClass(headline, "s2"))
	}
	if article := firstElement(root, func(node *html.Node) bool {
		return source.Attr(node, "itemprop") == "articleBody"
	}); article != nil {
		result.props["description"] = source.Text(article)
		for heading := range source.Elements(article, "h2") {
			match := marketResearchLotPattern.FindStringSubmatch(source.Text(heading))
			if len(match) == 3 {
				result.lots = append(result.lots, entities.ProcurementLot{
					ID: match[1], Number: match[1], Subject: match[2],
				})
			}
		}
	}
	for i := range result.lots {
		if result.address != "" {
			result.lots[i].DeliveryPlaces = []string{result.address}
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
		columns := map[string]int{}
		for row := range source.Elements(table, "tr") {
			cells := classicCells(row)
			if source.HasClass(row, "thead") {
				for i, label := range cells {
					columns[strings.ToLower(strings.Join(strings.Fields(source.Text(label)), " "))] = i
				}
				continue
			}
			name := classicPositionCell(cells, columns, "наименование")
			if name == "" {
				continue
			}
			items = append(items, entities.ProcurementItem{
				ID:       classicPositionCell(cells, columns, "№"),
				Name:     name,
				Quantity: quantity(classicPositionCell(cells, columns, "количество")),
				Unit:     classicPositionCell(cells, columns, "единицы измерения"),
			})
		}
	}

	return items
}

func classicCells(row *html.Node) []*html.Node {
	var cells []*html.Node
	for cell := row.FirstChild; cell != nil; cell = cell.NextSibling {
		if cell.Type == html.ElementNode && (cell.Data == "td" || cell.Data == "th") {
			cells = append(cells, cell)
		}
	}
	return cells
}

func classicPositionCell(cells []*html.Node, columns map[string]int, label string) string {
	i, ok := columns[label]
	if !ok || i >= len(cells) {
		return ""
	}
	return source.Text(cells[i])
}

// parseNext reads the /app/market-next/ page, which is server-rendered with stable data-xid markers.
func parseNext(root *html.Node) page {
	result := page{props: make(map[string]string)}
	result.title = source.Text(source.FirstClass(root, "trade-header-title"))
	if id := byXID(root, "trade-id"); id != nil {
		if match := numberPattern.FindStringSubmatch(source.Text(id)); match != nil {
			result.number = match[2]
		}
	}
	if step := source.FirstClass(root, "cds-steps__item--current"); step != nil {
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
	readNextTerms(root, result.props)

	return result
}

func readNextTerms(root *html.Node, props map[string]string) {
	kind := strings.TrimSpace(strings.TrimPrefix(source.Text(byXID(root, "trade-type")), "Тип процедуры"))
	if kind != "" {
		props["tradeType"] = kind
	}
	for _, field := range []struct{ xid, property string }{
		{xid: "delivery-widget-payment", property: "paymentTerms"},
		{xid: "delivery-widget-delivery-terms", property: "deliveryTerms"},
		{xid: "delivery-widget-okpd-categories", property: "okpdCategories"},
	} {
		section := byXID(root, field.xid)
		if section == nil {
			continue
		}
		text := source.Text(byXID(section, "collapsable-text"))
		if text == "" {
			text = source.Text(section)
		}
		if text != "" {
			props[field.property] = text
		}
	}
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
