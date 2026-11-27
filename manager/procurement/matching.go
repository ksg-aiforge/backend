package procurement

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/matching"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/qualification"
	"git.limits.run/ksg/ai_forge/backend/storage"
)

type MatchingStore interface {
	storage.ProcurementQualification
	RunInTx(context.Context, func(context.Context) error) error
	RunInReadTx(context.Context, func(context.Context) error) error
	MatchingCandidates(context.Context, entities.ProcurementKey, int) ([]entities.ProcurementKey, error)
	IndexGeneration(context.Context, string) (string, error)
	ScheduleMatch(context.Context, entities.MatchKey) error
	PruneMatches(context.Context, entities.ProcurementKey, []string) error
	ClaimMatch(context.Context, time.Duration) (*entities.MatchClaim, error)
	CompleteMatch(context.Context, entities.MatchClaim, json.RawMessage, []entities.MatchUnit) error
	FailMatch(context.Context, entities.MatchClaim, string, bool, time.Duration) error
	MatchRows(context.Context, entities.MatchKey) ([]entities.MatchState, error)
}
type MatchingManager struct {
	store                                MatchingStore
	documents                            DocumentExtractor
	neural                               matching.Model
	selector                             matching.Selector
	index, qualificationVersion, version string
	after                                entities.ProcurementKey
}
type MatchingVersions struct{ Index, Qualification, Pipeline string }

func NewMatchingManager(store MatchingStore, documents DocumentExtractor, n matching.Model, s matching.Selector, v MatchingVersions) *MatchingManager {
	return &MatchingManager{store: store, documents: documents, neural: n, selector: s, index: v.Index, qualificationVersion: v.Qualification, version: v.Pipeline}
}

type admissionInput struct {
	key   entities.MatchKey
	input entities.QualificationInput
}

func (m *MatchingManager) admissions(ctx context.Context, key entities.ProcurementKey) (map[string]admissionInput, error) {
	generation, err := m.store.IndexGeneration(ctx, m.index)
	if err != nil {
		return nil, err
	}
	result := map[string]admissionInput{}
	if generation == "" {
		return result, nil
	}
	input, decisions, err := m.store.ReadQualification(ctx, key, m.qualificationVersion)
	if err != nil {
		return nil, err
	}
	if input.CardVersion == "" || input.Card.Status != entities.ProcurementStatusOpen || (input.Card.Deadline != nil && !input.Card.Deadline.After(time.Now())) {
		return result, nil
	}
	units := qualificationInputs(input)
	for _, decision := range decisions {
		d := qualification.CompleteAdmission(decision)
		if d.State != entities.QualificationAdmitted || d.Selection != entities.QualificationFull || d.EvaluationState == entities.QualificationEvaluationPending {
			continue
		}
		for _, unit := range units {
			if qualificationCardFacts(unit).LotID != d.LotID {
				continue
			}
			version := matching.Digest(input.Version, m.qualificationVersion, generation, m.version)
			result[d.LotID] = admissionInput{entities.MatchKey{ProcurementKey: key, Lot: d.LotID, Version: version}, unit}
		}
	}
	return result, nil
}
func (m *MatchingManager) Schedule(ctx context.Context) error {
	generation, err := m.store.IndexGeneration(ctx, m.index)
	if err != nil || generation == "" {
		return err
	}
	keys, err := m.store.MatchingCandidates(ctx, m.after, 50)
	if err != nil {
		return err
	}
	for _, k := range keys {
		if err := m.store.RunInTx(ctx, func(ctx context.Context) error {
			admitted, err := m.admissions(ctx, k)
			if err != nil {
				return err
			}
			keep := make([]string, 0, len(admitted))
			for lot, input := range admitted {
				if err = m.store.ScheduleMatch(ctx, input.key); err != nil {
					return err
				}
				keep = append(keep, lot)
			}
			return m.store.PruneMatches(ctx, k, keep)
		}); err != nil {
			return err
		}
		m.after = k
	}
	if len(keys) < 50 {
		m.after = entities.ProcurementKey{}
	}
	return nil
}
func (m *MatchingManager) current(ctx context.Context, c entities.MatchClaim) (entities.QualificationInput, error) {
	inputs, err := m.admissions(ctx, c.ProcurementKey)
	if err != nil {
		return entities.QualificationInput{}, err
	}
	unit, ok := inputs[c.Lot]
	if !ok || unit.key.Version != c.Version {
		return entities.QualificationInput{}, storage.ErrStaleLease
	}
	return unit.input, nil
}
func (m *MatchingManager) ProcessNext(ctx context.Context, _ entities.ProcurementStage) (bool, error) {
	gen, err := m.store.IndexGeneration(ctx, m.index)
	if err != nil || gen == "" {
		return false, err
	}
	c, err := m.store.ClaimMatch(ctx, 8*time.Minute)
	if err != nil || c == nil {
		return false, err
	}
	var in entities.QualificationInput
	err = m.store.RunInReadTx(ctx, func(ctx context.Context) error { var e error; in, e = m.current(ctx, *c); return e })
	if errors.Is(err, storage.ErrStaleLease) {
		return true, nil
	}
	if err != nil {
		return true, err
	}
	work, cancel := context.WithDeadline(ctx, c.Until.Add(-5*time.Second))
	defer cancel()
	out, children, err := m.process(work, *c, in)
	if ctx.Err() != nil {
		return true, ctx.Err()
	}
	if err != nil {
		if errors.Is(err, storage.ErrStaleLease) {
			return true, nil
		}
		code := "matching_operation_failed"
		retry := c.Attempts < 3
		var f *matching.Failure
		if errors.As(err, &f) {
			code = f.Code
			retry = f.Retry
		}
		if errors.Is(err, context.DeadlineExceeded) {
			retry = true
			code = "work_deadline"
		}
		if err = m.store.FailMatch(ctx, *c, code, retry, 10*time.Second); errors.Is(err, storage.ErrStaleLease) {
			return true, nil
		}
		return true, err
	}
	err = m.store.RunInTx(ctx, func(ctx context.Context) error {
		if _, err := m.current(ctx, *c); err != nil {
			return err
		}
		return m.store.CompleteMatch(ctx, *c, out, children)
	})
	if errors.Is(err, storage.ErrStaleLease) {
		err = nil
	}
	return true, err
}
func (m *MatchingManager) process(ctx context.Context, c entities.MatchClaim, in entities.QualificationInput) (json.RawMessage, []entities.MatchUnit, error) {
	if c.Unit == "" {
		set, err := matching.ExtractLines(ctx, c, in, m.documents, m.neural)
		if err != nil {
			return nil, nil, err
		}
		units := make([]entities.MatchUnit, len(set.Lines))
		for i, line := range set.Lines {
			b, e := json.Marshal(line)
			if e != nil {
				return nil, nil, e
			}
			units[i] = entities.MatchUnit{ID: fmt.Sprintf("%08d", i+1), Input: b}
		}
		set.Lines = nil
		b, e := json.Marshal(set)
		return b, units, e
	}
	var line matching.Line
	if err := json.Unmarshal(c.Input, &line); err != nil {
		return nil, nil, err
	}
	match, err := m.selector.Match(ctx, c, line)
	if err != nil {
		return nil, nil, err
	}
	b, err := json.Marshal(match)
	return b, nil, err
}

type MatchedItem struct {
	Line         matching.Line       `json:"line"`
	Match        matching.LineMatch  `json:"matching"`
	CatalogMatch *matching.Component `json:"catalogMatch,omitempty"`
}
type DraftLine struct {
	SourceRow string `json:"sourceRow"`
	Number    string `json:"number"`
	matching.Component
}
type MatchingResult struct {
	Version      string                  `json:"version,omitempty"`
	State        string                  `json:"quotePrep"`
	Items        []MatchedItem           `json:"items"`
	Lines        []DraftLine             `json:"lines,omitempty"`
	Total        string                  `json:"totalRub,omitempty"`
	Reasons      []string                `json:"reasons,omitempty"`
	Requirements matching.RequirementSet `json:"requirements"`
}

func (m *MatchingManager) GetMatching(ctx context.Context, key entities.ProcurementKey, lot string) (MatchingResult, error) {
	var result MatchingResult
	err := m.store.RunInReadTx(ctx, func(ctx context.Context) error {
		result = MatchingResult{State: "not_started"}
		inputs, err := m.admissions(ctx, key)
		if err != nil {
			return err
		}
		unit, ok := inputs[lot]
		if !ok {
			return nil
		}
		rows, err := m.store.MatchRows(ctx, unit.key)
		if err != nil || len(rows) == 0 {
			return err
		}
		result, err = assembleMatch(rows, unit.input.Card.Price)
		result.Version = unit.key.Version
		return err
	})
	return result, err
}
func assembleMatch(rows []entities.MatchState, ceiling *string) (MatchingResult, error) {
	result := MatchingResult{State: "needs_data", Items: []MatchedItem{}}
	if !rows[0].Done || rows[0].Reason != "" {
		result.Reasons = append(result.Reasons, rows[0].Reason)
		return result, nil
	}
	if err := json.Unmarshal(rows[0].Output, &result.Requirements); err != nil {
		return result, err
	}
	total := new(big.Rat)
	complete := true
	for _, row := range rows[1:] {
		var item MatchedItem
		if err := json.Unmarshal(row.Input, &item.Line); err != nil {
			return result, err
		}
		if row.Done && row.Reason == "" {
			if err := json.Unmarshal(row.Output, &item.Match); err != nil {
				return result, err
			}
		} else {
			item.Match.State = "processing"
			if row.Done {
				item.Match.State = "error"
			}
			item.Match.Reason = row.Reason
		}
		q := item.Match.Quote
		if q != nil && len(q.Components) == 1 {
			item.CatalogMatch = &q.Components[0]
		}
		result.Items = append(result.Items, item)
		if !row.Done || row.Reason != "" {
			complete = false
		}
		if item.Match.State != "matched" || q == nil {
			continue
		}
		for _, c := range q.Components {
			result.Lines = append(result.Lines, DraftLine{item.Line.Ref, item.Line.Number, c})
		}
		v, ok := new(big.Rat).SetString(q.Total)
		if !ok {
			return result, errors.New("invalid stored matching amount")
		}
		total.Add(total, v)
	}
	partial := false
	for _, f := range result.Requirements.LotFacts {
		if f.Field == "partial_bid" {
			if f.Qualifier != "allowed" || f.Action == "conflict" {
				partial = false
				break
			}
			partial = len(f.Evidence) > 0
		}
	}
	fully := len(result.Items) > 0
	for _, i := range result.Items {
		fully = fully && i.Match.State == "matched"
	}
	if !result.Requirements.Complete || !complete || (!fully && !partial) || len(result.Lines) == 0 {
		result.Lines = nil
		result.Reasons = append(result.Reasons, "Состав предложения требует проверки")
		return result, nil
	}
	result.Total = total.FloatString(2)
	if ceiling != nil {
		n, ok := new(big.Rat).SetString(strings.ReplaceAll(*ceiling, ",", "."))
		if ok && total.Cmp(n) > 0 {
			result.Reasons = append(result.Reasons, "Сумма превышает НМЦ")
			return result, nil
		}
	}
	result.State = "draft"
	result.Reasons = append(result.Reasons, "Требуется подтверждение поставки и срока действия цены")
	return result, nil
}
