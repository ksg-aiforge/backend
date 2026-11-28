//nolint:goconst // Matching state strings are persisted wire values.
package procurement

import (
	"context"
	"encoding/json"
	"errors"
	"math/big"
	"slices"
	"strings"
	"time"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/matching"
)

type CatalogMatch struct {
	SKU   string       `json:"sku"`
	Name  string       `json:"name"`
	Price *json.Number `json:"priceRub,omitempty"`
}
type MatchedItem struct {
	Name         string             `json:"name"`
	Qty          string             `json:"qty,omitempty"`
	Unit         string             `json:"unit,omitempty"`
	Line         matching.Line      `json:"line"`
	Match        matching.LineMatch `json:"matching"`
	CatalogMatch *CatalogMatch      `json:"catalogMatch,omitempty"`
}
type DraftLine struct {
	productID int64
	SourceRow string      `json:"sourceRow"`
	Number    string      `json:"number"`
	Name      string      `json:"name"`
	SKU       string      `json:"sku"`
	Qty       int64       `json:"qty"`
	Price     json.Number `json:"priceRub"`
	Sum       json.Number `json:"sumRub"`
	// ManualCheck marks a line whose customer terms the catalog could not prove.
	ManualCheck bool   `json:"manualCheck,omitempty"`
	Note        string `json:"note,omitempty"`
}
type QuoteDraft struct {
	Lines            []DraftLine `json:"lines"`
	Total            json.Number `json:"totalRub"`
	CreatedAt        time.Time   `json:"createdAt"`
	NMCUnconfirmed   bool        `json:"nmcUnconfirmed,omitempty"`
	RequiresApproval bool        `json:"requiresApproval"`
}
type MatchingResult struct {
	Key               entities.ProcurementKey `json:"procurement"`
	Lot               string                  `json:"lot"`
	Generation        string                  `json:"catalogGeneration,omitempty"`
	Version           string                  `json:"version,omitempty"`
	State             string                  `json:"quotePrep"`
	Items             []MatchedItem           `json:"items"`
	QuoteDraft        *QuoteDraft             `json:"quoteDraft,omitempty"`
	Reasons           []string                `json:"reasons,omitempty"`
	Requirements      matching.RequirementSet `json:"requirements"`
	NeedsReview       bool                    `json:"needsReview,omitempty"`
	ComplexSubmission bool                    `json:"complexSubmission,omitempty"`
}

func (m *MatchingManager) GetMatching(
	ctx context.Context,
	key entities.ProcurementKey,
	lot string,
) (MatchingResult, error) {

	var result MatchingResult
	err := m.store.RunInReadTx(ctx, func(ctx context.Context) error {
		result = MatchingResult{Key: key, Lot: lot, State: "not_started"}
		inputs, err := m.admissions(ctx, key)
		if err != nil {
			return err
		}
		unit, ok := inputs[lot]
		if !ok {
			return nil
		}
		rows, err := m.store.MatchRows(ctx, unit.key)
		if err != nil {
			return err
		}
		if len(rows) != 0 {
			result, err = assembleMatch(rows, unit.ceiling)
		}
		result.NeedsReview = result.NeedsReview || unit.decision.NeedsReview
		result.ComplexSubmission = unit.decision.ComplexSubmission
		result.Reasons = append(result.Reasons, unit.decision.ReviewReasons...)
		result.Version = unit.key.Version
		result.Key, result.Lot, result.Generation = key, lot, unit.generation
		return err
	})
	return result, err
}
func readMatchedItem(r entities.MatchState) (MatchedItem, error) {
	var item MatchedItem
	if err := json.Unmarshal(r.Input, &item.Line); err != nil {
		return item, err
	}
	item.Name = item.Line.Value("product")
	if item.Name == "" {
		item.Name = item.Line.Raw
	}
	item.Qty, item.Unit = item.Line.Value("order_qty"), item.Line.Value("order_unit")
	if !r.Done || r.Reason != "" {
		item.Match.State = "processing"
		if r.Done {
			item.Match.State = "error"
		}
		item.Match.Reason = r.Reason
		return item, nil
	}
	if err := json.Unmarshal(r.Output, &item.Match); err != nil {
		return item, err
	}
	if q := item.Match.Quote; q != nil && len(q.Components) == 1 {
		c := q.Components[0]
		view := &CatalogMatch{SKU: c.SKU, Name: c.Name}
		if c.Price != nil {
			v := json.Number(*c.Price)
			view.Price = &v
		}
		item.CatalogMatch = view
	}
	return item, nil
}
func partialAllowed(set matching.RequirementSet) bool {
	allowed := false
	for _, f := range set.LotFacts {
		if f.Field != partialBid {
			continue
		}
		if f.Qualifier != permissionAllowed || f.Action == "conflict" || len(f.Evidence) == 0 {
			return false
		}
		allowed = true
	}
	return allowed
}
func draftFrom(items []MatchedItem, at time.Time) (*QuoteDraft, *big.Rat, error) {
	draft := &QuoteDraft{CreatedAt: at}
	total := new(big.Rat)
	for _, item := range items {
		if item.Match.State != matchedRow {
			continue
		}
		q := item.Match.Quote
		if q == nil {
			return nil, nil, errors.New("matched row has no quote")
		}
		for _, c := range q.Components {
			if c.Price == nil {
				return nil, nil, errors.New("matched component has no price")
			}
			draft.Lines = append(
				draft.Lines,
				DraftLine{
					productID:   c.ProductID,
					SourceRow:   item.Line.Ref,
					Number:      item.Line.Number,
					Name:        c.Name,
					SKU:         c.SKU,
					Qty:         c.Quantity,
					Price:       json.Number(*c.Price),
					Sum:         json.Number(c.Sum),
					ManualCheck: item.Match.ManualCheck,
					Note:        item.Match.Note,
				},
			)
		}
		v, ok := new(big.Rat).SetString(q.Total)
		if !ok {
			return nil, nil, errors.New("invalid stored amount")
		}
		total.Add(total, v)
	}
	draft.Total = json.Number(total.FloatString(2))
	return draft, total, nil
}

// readItems reads the matched items of the item rows; ready is false while any item needs a look.
func readItems(rows []entities.MatchState, partial bool, at time.Time) ([]MatchedItem, bool, time.Time, error) {
	items, ready := []MatchedItem{}, true
	for _, row := range rows[1:] {
		item, err := readMatchedItem(row)
		if err != nil {
			return nil, false, at, err
		}
		items = append(items, item)
		if !row.Done || row.Reason != "" || (!partial && item.Match.State != matchedRow) {
			ready = false
		}
		if row.RecordedAt.After(at) {
			at = row.RecordedAt
		}
	}
	return items, ready, at, nil
}
func assembleMatch(rows []entities.MatchState, ceiling *string) (MatchingResult, error) {
	result := MatchingResult{State: "needs_data", Items: []MatchedItem{}}
	root := rows[0]
	if !root.Done || root.Reason != "" {
		result.Reasons = append(result.Reasons, root.Reason)
		return result, nil
	}
	if err := json.Unmarshal(root.Output, &result.Requirements); err != nil {
		return result, err
	}
	if !result.Requirements.Complete {
		result.NeedsReview = true
		result.Reasons = append(result.Reasons, "Состав и условия закупки подтверждены не полностью")
	}
	items, ready, at, err := readItems(rows, partialAllowed(result.Requirements), root.RecordedAt)
	if err != nil {
		return result, err
	}
	result.Items = items
	if !ready {
		result.Reasons = append(result.Reasons, "Состав предложения требует проверки")
		return result, nil
	}
	draft, total, err := draftFrom(result.Items, at)
	if err != nil {
		return result, err
	}
	if len(draft.Lines) == 0 {
		return result, nil
	}
	if ceiling == nil {
		draft.NMCUnconfirmed = true
		result.Reasons = append(result.Reasons, "НМЦ не подтверждена")
	} else {
		n, ok := new(big.Rat).SetString(strings.ReplaceAll(*ceiling, ",", "."))
		if !ok || total.Cmp(n) > 0 {
			result.Reasons = append(result.Reasons, "НМЦ не подтверждена или превышена")
			return result, nil
		}
	}
	draft.RequiresApproval = true
	if slices.ContainsFunc(draft.Lines, func(l DraftLine) bool { return l.ManualCheck }) {
		result.Reasons = append(result.Reasons, "Есть условия заказчика, не проверенные по каталогу")
	}
	result.QuoteDraft = draft
	result.State = "draft"
	result.Reasons = append(result.Reasons, "Требуется подтверждение поставки и срока действия цены")
	return result, nil
}

const (
	partialBid        = "partial_bid"
	permissionAllowed = "allowed"
	matchedRow        = "matched"
)

const noCatalogMatch = "no_match"
