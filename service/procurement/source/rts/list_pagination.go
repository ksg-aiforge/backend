package rts

import (
	"encoding/json"
	"errors"
	"math"
	"net/url"
	"strings"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

const (
	pageOverlap      = 2
	pageStep         = pageSize - pageOverlap
	listCursorPrefix = "rts1:"
)

type listCursor struct {
	Skip     int      `json:"skip"`
	Previous []string `json:"previous"`
}

func parseListCursor(value string) (listCursor, error) {
	if value == "" {
		return listCursor{}, nil
	}
	raw, ok := strings.CutPrefix(value, listCursorPrefix)
	var cursor listCursor
	if !ok || json.Unmarshal([]byte(raw), &cursor) != nil ||
		cursor.Skip <= 0 || cursor.Skip > math.MaxInt-pageSize || cursor.Skip%pageStep != 0 ||
		len(cursor.Previous) != pageSize {

		return listCursor{}, errors.New("invalid RTS list cursor")
	}
	seen := make(map[string]bool, len(cursor.Previous))
	for _, id := range cursor.Previous {
		if id == "" || strings.ContainsRune(id, '/') || seen[id] {
			return listCursor{}, errors.New("invalid RTS list cursor card ID")
		}
		seen[id] = true
	}
	return cursor, nil
}

// advance checks the overlap before reporting progress through the mutable search results.
func (c listCursor) advance(
	cards []entities.ProcurementSummary, last bool,
) ([]entities.ProcurementSummary, string, error) {

	previous := make(map[string]int, len(c.Previous))
	for index, id := range c.Previous {
		previous[id] = index
	}

	ids := make([]string, 0, len(cards))
	seen := make(map[string]bool, len(cards))
	var fresh []entities.ProcurementSummary
	lastKnown := -1
	overlap := false
	for _, card := range cards {
		address, err := url.Parse(card.CardURL)
		if err != nil {
			return nil, "", errors.New("RTS aggregator list card URL is invalid")
		}
		id := listCardID(address.Path)
		if id == "" || seen[id] {
			return nil, "", errors.New("RTS aggregator list card IDs are missing or repeated")
		}
		seen[id] = true
		ids = append(ids, id)
		index, known := previous[id]
		if !known {
			fresh = append(fresh, card)
			continue
		}
		if index <= lastKnown {
			return nil, "", errors.New("RTS aggregator reordered the overlapping cards")
		}
		lastKnown = index
		// A single insertion ahead of the boundary can shift the overlap one row to the right.
		overlap = overlap || (index >= len(c.Previous)-pageOverlap && len(ids) <= pageOverlap+1)
	}
	if len(previous) > 0 && !overlap {
		return nil, "", errors.New("RTS aggregator list lost its overlap with the previous page")
	}
	if len(fresh) == 0 && (!last || len(cards) == pageSize) {
		return nil, "", errors.New("RTS aggregator list did not advance")
	}
	if last {
		return fresh, "", nil
	}

	next, err := json.Marshal(listCursor{Skip: c.Skip + pageStep, Previous: ids})
	if err != nil {
		return nil, "", err
	}
	return fresh, listCursorPrefix + string(next), nil
}

func listCardID(path string) string {
	id, ok := strings.CutPrefix(strings.TrimSuffix(path, "/"), "/search/number/")
	if !ok || strings.ContainsRune(id, '/') {
		return ""
	}
	return id
}
