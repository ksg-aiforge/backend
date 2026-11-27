package b2bcenter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

type lotPage struct {
	Count         *int           `json:"count"`
	PositionCount *int           `json:"positions_count"`
	Groups        []lotAggregate `json:"groups_aggregates"`
}

type lotAggregate struct {
	Group struct {
		ID     numericID `json:"id"`
		Fields struct {
			Values []positionField `json:"fields_values"`
		} `json:"fields_values"`
	} `json:"position_group"`
	Positions positionCount `json:"positions_aggregates_list"`
}

func (r *positionRead) lots(
	ctx context.Context, trade numericID, visible map[string][]entities.ProcurementItem,
) ([]entities.ProcurementLot, error) {

	page, err := r.firstLotPage(ctx, trade)
	if err != nil {
		return nil, err
	}
	count, positionCount := *page.Count, *page.PositionCount

	lots := make([]entities.ProcurementLot, 0, count)
	seenLots := make(map[string]bool, count)
	positionsRead := 0
	for {
		for _, entry := range page.Groups {
			id := strconv.FormatInt(entry.Group.ID.Value, 10)
			lot, readErr := r.readLot(ctx, trade, entry, visible[id], seenLots[id])
			if readErr != nil {
				return nil, readErr
			}
			positionsRead += len(lot.Items)
			seenLots[id] = true
			lots = append(lots, lot)
		}
		if len(lots) == count {
			break
		}
		page, err = r.lotPage(ctx, trade, len(lots))
		if err != nil {
			return nil, err
		}
		if *page.Count != count || *page.PositionCount != positionCount {
			return nil, errors.New("B2B-Center lot counts changed during pagination")
		}
	}
	if err = verifyLotCoverage(visible, seenLots, positionsRead, positionCount); err != nil {
		return nil, err
	}
	return lots, nil
}

func (r *positionRead) firstLotPage(ctx context.Context, trade numericID) (lotPage, error) {
	page, err := r.lotPage(ctx, trade, 0)
	if err != nil {
		return lotPage{}, err
	}
	allPositions, err := r.page(ctx, trade, numericID{}, 0)
	if err != nil {
		return lotPage{}, err
	}
	if *allPositions.Count != *page.PositionCount {
		return lotPage{}, errors.New("B2B-Center grouped and total position counts disagree")
	}
	return page, nil
}

func verifyLotCoverage(
	visible map[string][]entities.ProcurementItem, seenLots map[string]bool, loadedPositions, expectedPositions int,
) error {

	if loadedPositions != expectedPositions {
		return errors.New("incomplete B2B-Center grouped position list")
	}
	for id := range visible {
		if !seenLots[id] {
			return errors.New("B2B-Center lot list disagrees with the published table")
		}
	}
	return nil
}

func (r *positionRead) readLot(
	ctx context.Context, trade numericID, entry lotAggregate, visible []entities.ProcurementItem, alreadyRead bool,
) (entities.ProcurementLot, error) {

	if alreadyRead {
		return entities.ProcurementLot{}, errors.New("B2B-Center returned a repeated lot")
	}
	if entry.Group.ID.Value <= 0 || entry.Positions.Count == nil {
		return entities.ProcurementLot{}, errors.New("invalid or incomplete B2B-Center lot")
	}
	lot := entities.ProcurementLot{ID: strconv.FormatInt(entry.Group.ID.Value, 10)}
	for _, field := range entry.Group.Fields.Values {
		switch field.Name {
		case "subject":
			lot.Subject = strings.Join(strings.Fields(field.Text), " ")
		case "number":
			lot.Number = strings.TrimSpace(field.Text)
		}
	}
	if lot.Subject == "" {
		return entities.ProcurementLot{}, errors.New("B2B-Center lot title is missing")
	}
	items, err := r.all(ctx, trade, entry.Group.ID, entry.Positions.Count, visible)
	if err != nil {
		return entities.ProcurementLot{}, fmt.Errorf("reading B2B-Center lot %s: %w", lot.ID, err)
	}
	lot.Items = items
	return lot, nil
}

func (r *positionRead) lotPage(ctx context.Context, trade numericID, offset int) (lotPage, error) {
	input := struct {
		ID            numericID       `json:"trade_id"`
		Offset        int             `json:"offset"`
		Limit         int             `json:"limit"`
		PositionLimit int             `json:"positions_aggregates_in_group_limit"`
		Filter        json.RawMessage `json:"filter"`
		Search        json.RawMessage `json:"position_group_search_params"`
	}{
		ID: trade, Offset: offset, Limit: positionPageSize, PositionLimit: positionPageSize,
		Filter: json.RawMessage(`{"fields":[{"field_name":"position"},{"field_name":"position_group"},
			{"field_name":"positions_aggregates_list"}]}`),
		Search: json.RawMessage(`{}`),
	}
	var output struct {
		List lotPage `json:"positions_groups_aggregates_list"`
	}
	if err := r.fetch(ctx, "get_positions_groups_aggregates_list", input, &output); err != nil {
		return lotPage{}, fmt.Errorf("reading B2B-Center lots at offset %d: %w", offset, err)
	}
	page := output.List
	if page.Count == nil || *page.Count < offset || *page.Count > maxPositions ||
		page.PositionCount == nil || *page.PositionCount < 0 || *page.PositionCount > maxPositions ||
		len(page.Groups) != min(positionPageSize, *page.Count-offset) {

		return lotPage{}, errors.New("incomplete B2B-Center lot page")
	}
	return page, nil
}
