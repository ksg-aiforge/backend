package procurement

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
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
	ReadyMatchingCandidates(context.Context, string, entities.ProcurementKey, int) ([]entities.ProcurementKey, error)
	IndexGeneration(context.Context, string) (string, error)
	ScheduleMatch(context.Context, entities.MatchKey) error
	PruneMatches(context.Context, entities.ProcurementKey, []string) error
	ClaimMatch(context.Context, string, time.Duration) (*entities.MatchClaim, error)
	CompleteMatch(context.Context, entities.MatchClaim, json.RawMessage, []entities.MatchUnit) error
	FailMatch(context.Context, entities.MatchClaim, string, bool, time.Duration) error
	MatchRows(context.Context, entities.MatchKey) ([]entities.MatchState, error)
}
type MatchingManager struct {
	readyMu                              sync.Mutex
	verifiedGeneration                   string
	store                                MatchingStore
	documents                            DocumentExtractor
	neural                               matching.Model
	selector                             matching.Selector
	index, qualificationVersion, version string
	after                                entities.ProcurementKey
	readyAfter                           entities.ProcurementKey
}
type MatchingVersions struct{ Index, Qualification, Pipeline string }

func NewMatchingManager(
	store MatchingStore,
	documents DocumentExtractor,
	n matching.Model,
	s matching.Selector,
	v MatchingVersions,
) *MatchingManager {

	return &MatchingManager{
		store:                store,
		documents:            documents,
		neural:               n,
		selector:             s,
		index:                v.Index,
		qualificationVersion: v.Qualification,
		version:              v.Pipeline,
	}
}

type admissionInput struct {
	ceiling    *string
	decision   entities.QualificationAdmission
	generation string
	key        entities.MatchKey
	input      entities.QualificationInput
}

func (m *MatchingManager) admissions(
	ctx context.Context,
	key entities.ProcurementKey,
) (map[string]admissionInput, error) {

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
	if input.CardVersion == "" || input.Card.Status == entities.ProcurementStatusAwaitingOpen ||
		input.Card.SubmissionClosed(time.Now()) {

		return result, nil
	}
	units := qualificationInputs(input)
	for _, decision := range decisions {
		d := qualification.CompleteAdmission(decision)
		selectable := d.Selection == entities.QualificationFull ||
			d.Selection == entities.QualificationPreliminary
		if !selectable || d.State != entities.QualificationAdmitted ||
			d.EvaluationState == entities.QualificationEvaluationPending {

			continue
		}
		for _, unit := range units {
			if qualificationCardFacts(unit).LotID != d.LotID {
				continue
			}
			scopeDocuments(&unit, len(units) > 1)
			version := matching.Digest(input.Version, m.qualificationVersion, generation, m.version)
			result[d.LotID] = admissionInput{
				ceiling:  qualification.MatchingCeiling(unit.Card, d),
				decision: d, generation: generation, input: unit,
				key: entities.MatchKey{
					ProcurementKey: key,
					Lot:            d.LotID,
					Scope:          matching.Digest(m.version, m.qualificationVersion, generation),
					Version:        version,
				},
			}
		}
	}
	return result, nil
}
func scopeDocuments(in *entities.QualificationInput, separate bool) {
	if separate {
		for i := range in.Documents {
			in.Documents[i].SharedAcrossLots = in.Documents[i].File.LotID == ""
		}
	}
}

// ready probes the search path once per published generation with the agent's own access key.
func (m *MatchingManager) ready(ctx context.Context) (string, error) {
	generation, err := m.store.IndexGeneration(ctx, m.index)
	if err != nil || generation == "" {
		return "", err
	}
	m.readyMu.Lock()
	defer m.readyMu.Unlock()
	if m.verifiedGeneration != generation {
		hits, e := m.selector.Index.Search(ctx, entities.CatalogQuery{Specific: "программное обеспечение"})
		if e != nil {
			return "", e
		}
		if len(hits) == 0 {
			return "", errors.New("published catalog index returned no candidates")
		}
		m.verifiedGeneration = generation
	}
	return generation, nil
}
func (m *MatchingManager) Schedule(ctx context.Context) error {
	generation, err := m.ready(ctx)
	if err != nil || generation == "" {
		return err
	}
	const batchSize = 50
	// Reserve part of each tick for pruning matches whose qualification or catalog scope changed.
	const readyLimit = 40
	ready, err := m.store.ReadyMatchingCandidates(ctx, m.qualificationVersion, m.readyAfter, readyLimit)
	if err != nil {
		return err
	}
	if scheduleErr := m.scheduleMatchingPage(ctx, ready, &m.readyAfter, readyLimit); scheduleErr != nil {
		return scheduleErr
	}
	sweepLimit := batchSize - len(ready)
	keys, err := m.store.MatchingCandidates(ctx, m.after, sweepLimit)
	if err != nil {
		return err
	}
	return m.scheduleMatchingPage(ctx, keys, &m.after, sweepLimit)
}

func (m *MatchingManager) scheduleMatchingPage(
	ctx context.Context,
	keys []entities.ProcurementKey,
	after *entities.ProcurementKey,
	limit int,
) error {

	for _, k := range keys {
		if err := m.store.RunInTx(ctx, func(ctx context.Context) error {
			admitted, loadErr := m.admissions(ctx, k)
			if loadErr != nil {
				return loadErr
			}
			keep := make([]string, 0, len(admitted))
			for lot, input := range admitted {
				if scheduleErr := m.store.ScheduleMatch(ctx, input.key); scheduleErr != nil {
					return scheduleErr
				}
				keep = append(keep, lot)
			}
			return m.store.PruneMatches(ctx, k, keep)
		}); err != nil {
			return err
		}
		*after = k
	}
	if len(keys) < limit {
		*after = entities.ProcurementKey{}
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
	gen, err := m.ready(ctx)
	if err != nil || gen == "" {
		return false, err
	}
	c, err := m.store.ClaimMatch(ctx, matching.Digest(m.version, m.qualificationVersion, gen), 8*time.Minute)
	if err != nil || c == nil {
		return false, err
	}
	var in entities.QualificationInput
	err = m.store.RunInReadTx(
		ctx,
		func(ctx context.Context) error { var e error; in, e = m.current(ctx, *c); return e },
	)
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
		code, retry := failureDisposition(err, c.Attempts)
		if err = m.store.FailMatch(ctx, *c, code, retry, 10*time.Second); errors.Is(err, storage.ErrStaleLease) {
			return true, nil
		}
		return true, err
	}
	err = m.store.RunInTx(ctx, func(ctx context.Context) error {
		if _, currentErr := m.current(ctx, *c); currentErr != nil {
			return currentErr
		}
		return m.store.CompleteMatch(ctx, *c, out, children)
	})
	if errors.Is(err, storage.ErrStaleLease) {
		err = nil
	}
	return true, err
}

func failureDisposition(err error, attempts int) (string, bool) {
	code := "matching_operation_failed"
	retry := attempts < 3
	if errors.Is(err, storage.ErrMatchingCallExhausted) {
		return "model_call_budget_exhausted", false
	}
	var f *matching.StageError
	if errors.As(err, &f) {
		code = f.Code
		retry = f.Retry && (strings.HasPrefix(f.Code, "model_rpc_") || attempts < 3)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		retry = attempts < 3
		code = "work_deadline"
	}
	return code, retry
}
func (m *MatchingManager) process(
	ctx context.Context,
	c entities.MatchClaim,
	in entities.QualificationInput,
) (json.RawMessage, []entities.MatchUnit, error) {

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
