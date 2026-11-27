package b2bcenter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/html"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source"
)

const (
	positionPageSize = 10
	maxPositions     = 1000
	maxPositionBytes = 16 << 20
	positionAPI      = "market/openapi/positions"
)

var (
	nextPositionCount    = regexp.MustCompile(`Всего:\s*(\d+)\s+из\s+(\d+)`)
	classicPositionCount = regexp.MustCompile(`Закупочные позиции\s*[-–]\s*(\d+)`)
)

type numericID struct {
	Value int64 `json:"value"`
}

type positionField struct {
	Name    string      `json:"field_sys_name"`
	Text    string      `json:"string_value"`
	Decimal json.Number `json:"decimal_value"`
}

type positionCount struct {
	Count     *int `json:"count"`
	Positions []struct {
		Position struct {
			ID     numericID `json:"id"`
			Fields struct {
				Values []positionField `json:"fields_values"`
			} `json:"fields_values"`
		} `json:"position"`
		Group struct {
			ID numericID `json:"id"`
		} `json:"position_group"`
	} `json:"positions_aggregates"`
}

type positionTemplate struct {
	TradeID numericID `json:"trade_id"`
	Fields  struct {
		Fields []struct {
			Name       string `json:"sys_name"`
			Additional struct {
				Scale *int `json:"scale"`
			} `json:"additional_data"`
		} `json:"fields"`
	} `json:"fields"`
}

type positionRead struct {
	connector     *Connector
	card          *source.Card
	bytes         int
	quantityScale *int
}

func (c *Connector) readClassicPositions(
	ctx context.Context, result *source.Card, address *url.URL,
) ([]entities.ProcurementItem, error) {

	root, err := c.fetchHTML(ctx, result, address)
	if err != nil {
		return nil, err
	}
	items := parsePositionsClassic(root)
	if match := classicPositionCount.FindStringSubmatch(source.Text(root)); len(match) == 2 {
		count, countErr := strconv.Atoi(match[1])
		if countErr != nil || count != len(items) {
			return nil, errors.New("incomplete B2B-Center classic positions table")
		}
	} else if len(items) == 0 {
		return nil, errors.New("B2B-Center classic positions are not confirmed")
	}
	if !uniquePositions(items) {
		return nil, errors.New("invalid B2B-Center classic position identity")
	}
	return items, nil
}

func (c *Connector) readNextLots(
	ctx context.Context, result *source.Card, address *url.URL, externalID string,
) ([]entities.ProcurementLot, error) {

	ctx, cancel := context.WithTimeout(ctx, 50*time.Second)
	defer cancel()
	root, err := c.fetchHTML(ctx, result, address)
	if err != nil {
		return nil, err
	}
	id, err := strconv.ParseInt(externalID, 10, 64)
	if err != nil || id < 1 {
		return nil, errors.New("invalid B2B-Center positions procedure ID")
	}
	reader := positionRead{connector: c, card: result}
	trade := numericID{Value: id}
	visible := parsePositionsNext(root)
	visibleLots, err := visiblePositionLots(root, visible)
	if err != nil {
		return nil, err
	}
	if len(visibleLots) > 0 {
		return reader.lots(ctx, trade, visibleLots)
	}

	var total *int
	if match := nextPositionCount.FindStringSubmatch(source.Text(root)); len(match) == 3 {
		shown, shownErr := strconv.Atoi(match[1])
		expected, totalErr := strconv.Atoi(match[2])
		if shownErr != nil || totalErr != nil || shown != len(visible) || expected < shown || expected > maxPositions {
			return nil, errors.New("invalid B2B-Center positions counter")
		}
		if shown == expected && uniquePositions(visible) {
			if shown == 0 {
				return nil, nil
			}
			return []entities.ProcurementLot{{ID: externalID, Items: visible}}, nil
		}
		total = &expected
	}
	items, err := reader.all(ctx, trade, numericID{}, total, visible)
	if err != nil || len(items) == 0 {
		return nil, err
	}
	return []entities.ProcurementLot{{ID: externalID, Items: items}}, nil
}

func visiblePositionLots(
	root *html.Node, visible []entities.ProcurementItem,
) (map[string][]entities.ProcurementItem, error) {

	visibleLots := make(map[string][]entities.ProcurementItem)
	for row := range source.Elements(root, "tr") {
		if lotID, ok := strings.CutPrefix(source.Attr(row, "data-row-key"), "lot:"); ok {
			visibleLots[lotID] = nil
		}
	}
	if len(visibleLots) > 0 {
		for _, item := range visible {
			lotID, positionID, ok := strings.Cut(item.ID, ":")
			if _, found := visibleLots[lotID]; !ok || !found {
				return nil, errors.New("B2B-Center mixes positions with unconfirmed lot ownership")
			}
			item.ID = positionID
			visibleLots[lotID] = append(visibleLots[lotID], item)
		}
		return visibleLots, nil
	}
	for _, item := range visible {
		if strings.Contains(item.ID, ":") {
			return nil, errors.New("B2B-Center returned a position with an unconfirmed lot")
		}
	}

	return visibleLots, nil
}

func (r *positionRead) all(
	ctx context.Context, id, groupID numericID, expected *int, visible []entities.ProcurementItem,
) ([]entities.ProcurementItem, error) {

	page, err := r.page(ctx, id, groupID, 0)
	if err != nil {
		return nil, err
	}
	total := *page.Count
	if expected != nil && *expected != total || len(visible) > total {
		return nil, errors.New("B2B-Center positions count changed")
	}
	if total == 0 {
		return nil, nil
	}
	scale, err := r.scale(ctx, id)
	if err != nil {
		return nil, err
	}

	items := make([]entities.ProcurementItem, 0, total)
	seen := make(map[string]bool, total)
	for {
		items, err = appendPositionPage(items, page, groupID, scale, seen)
		if err != nil {
			return nil, err
		}
		if len(items) == total {
			break
		}
		page, err = r.page(ctx, id, groupID, len(items))
		if err != nil {
			return nil, err
		}
		if *page.Count != total {
			return nil, errors.New("B2B-Center positions count changed during pagination")
		}
	}
	for i, expectedItem := range visible {
		if expectedItem.ID != items[i].ID || expectedItem.Name != items[i].Name ||
			expectedItem.Unit != items[i].Unit || !equalQuantity(expectedItem.Quantity, items[i].Quantity) {

			return nil, errors.New("B2B-Center positions disagree with the published table")
		}
	}
	return items, nil
}

func appendPositionPage(
	items []entities.ProcurementItem, page positionCount, groupID numericID, scale int, seen map[string]bool,
) ([]entities.ProcurementItem, error) {

	for _, entry := range page.Positions {
		item, itemErr := parsePosition(entry.Position.ID, entry.Position.Fields.Values, scale)
		if itemErr != nil {
			return nil, itemErr
		}
		if entry.Group.ID.Value != 0 && entry.Group.ID != groupID {
			return nil, errors.New("B2B-Center returned a position in another lot")
		}
		if seen[item.ID] {
			return nil, errors.New("B2B-Center returned a repeated position")
		}
		seen[item.ID] = true
		items = append(items, item)
	}
	return items, nil
}

func (r *positionRead) page(ctx context.Context, id, groupID numericID, offset int) (positionCount, error) {
	var group *numericID
	if groupID.Value > 0 {
		group = &groupID
	}
	input := struct {
		ID     numericID       `json:"trade_id"`
		Offset int             `json:"offset"`
		Limit  int             `json:"limit"`
		Filter json.RawMessage `json:"filter"`
		Search struct {
			Group *numericID `json:"group_id,omitempty"`
		} `json:"position_search_params"`
	}{
		ID: id, Offset: offset, Limit: positionPageSize,
		Filter: json.RawMessage(`{"fields":[{"field_name":"position"},{"field_name":"position_group"}]}`),
	}
	input.Search.Group = group
	var output struct {
		List positionCount `json:"positions_aggregates_list"`
	}
	if err := r.fetch(ctx, "get_positions_aggregates_list", input, &output); err != nil {
		return positionCount{}, fmt.Errorf("reading B2B-Center positions at offset %d: %w", offset, err)
	}
	page := output.List
	if page.Count == nil || *page.Count < offset || *page.Count > maxPositions ||
		len(page.Positions) != min(positionPageSize, *page.Count-offset) {

		return positionCount{}, errors.New("incomplete B2B-Center positions page")
	}
	return page, nil
}

func (r *positionRead) scale(ctx context.Context, id numericID) (int, error) {
	if r.quantityScale != nil {
		return *r.quantityScale, nil
	}
	input := struct {
		ID numericID `json:"trade_id"`
	}{ID: id}
	var output struct {
		Template positionTemplate `json:"position_fields_template"`
	}
	if err := r.fetch(ctx, "get_position_fields_template", input, &output); err != nil {
		return 0, fmt.Errorf("reading B2B-Center position template: %w", err)
	}
	if output.Template.TradeID != id {
		return 0, errors.New("B2B-Center returned another procedure's position template")
	}
	for _, field := range output.Template.Fields.Fields {
		if field.Name == "quantity" {
			if scale := field.Additional.Scale; scale != nil && *scale >= 0 && *scale <= 18 {
				r.quantityScale = scale
				return *scale, nil
			}
		}
	}
	return 0, errors.New("B2B-Center position quantity scale is missing or invalid")
}

func (r *positionRead) fetch(ctx context.Context, method string, input, output any) error {
	body, err := json.Marshal(input)
	if err != nil {
		return fmt.Errorf("encoding B2B-Center positions request: %w", err)
	}
	raw, _, err := source.Fetch(ctx, r.connector.client, source.HTTPRequest{
		Method: http.MethodPost,
		URL:    r.connector.endpoint.JoinPath(positionAPI, method),
		Body:   body,
	})
	r.bytes += len(raw.Data)
	if r.bytes > maxPositionBytes {
		return source.ErrBodyTooLarge
	}
	r.card.Raw = append(r.card.Raw, raw)
	if err != nil {
		return err
	}
	var envelope struct {
		Status struct {
			Code int `json:"code"`
		} `json:"status"`
	}
	if err = json.Unmarshal(raw.Data, &envelope); err != nil || envelope.Status.Code != 1 {
		return errors.New("B2B-Center did not return a successful positions response")
	}
	if err = json.Unmarshal(raw.Data, output); err != nil {
		return errors.New("B2B-Center returned invalid positions data")
	}
	return nil
}

func parsePosition(
	id numericID,
	fields []positionField,
	scale int,
) (entities.ProcurementItem, error) {

	var item entities.ProcurementItem
	for _, field := range fields {
		switch field.Name {
		case "subject":
			item.Name = strings.Join(strings.Fields(field.Text), " ")
		case "units":
			item.Unit = strings.TrimSpace(field.Text)
		case "quantity":
			if field.Decimal == "" {
				continue
			}
			value, err := field.Decimal.Int64()
			if err != nil || value < 0 {
				return item, errors.New("B2B-Center returned an invalid position quantity")
			}
			digits := strconv.FormatInt(value, 10)
			if scale > 0 {
				count := max(0, scale+1-len(digits))
				digits = strings.Repeat("0", count) + digits
				split := len(digits) - scale
				fraction := strings.TrimRight(digits[split:], "0")
				digits = digits[:split]
				if fraction != "" {
					digits += "." + fraction
				}
			}
			item.Quantity = &digits
		}
	}
	if id.Value < 1 || item.Name == "" {
		return item, errors.New("B2B-Center returned a position without identity or subject")
	}
	item.ID = strconv.FormatInt(id.Value, 10)
	return item, nil
}

func equalQuantity(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	left := strings.ReplaceAll(*a, ",", ".")
	if strings.Contains(left, ".") {
		left = strings.TrimRight(strings.TrimRight(left, "0"), ".")
	}
	return left == *b
}

func uniquePositions(items []entities.ProcurementItem) bool {
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		if item.ID == "" || seen[item.ID] {
			return false
		}
		seen[item.ID] = true
	}
	return true
}
