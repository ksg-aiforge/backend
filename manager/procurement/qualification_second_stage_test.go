package procurement

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/qualification"
)

type subjectVerifierFunc func(
	context.Context, qualification.ModelRequest,
) ([]qualification.ModelFinding, qualification.ModelUsage, error)

func (f subjectVerifierFunc) Verify(
	ctx context.Context, req qualification.ModelRequest,
) ([]qualification.ModelFinding, qualification.ModelUsage, error) {

	return f(ctx, req)
}

func (subjectVerifierFunc) Info() qualification.SubjectInfo {
	return qualification.SubjectInfo{Model: "second-model", Reasoning: "low", MaxTokens: 2800, Version: "second-v-1"}
}

const roofingName = "Кровельные работы на здании"

func roofingInput(id string) entities.QualificationInput {
	input := subjectFirstInput("tektorg", id)
	input.Card.Lots[0].Items[0].Name = roofingName
	return input
}

type stageAnswer = func(qualification.ModelRequest) ([]qualification.ModelFinding, error)

func answerWith(verdict entities.QualificationVerdict, quote string) stageAnswer {
	return func(req qualification.ModelRequest) ([]qualification.ModelFinding, error) {
		return subjectFinding(req, verdict, quote), nil
	}
}

// secondCalls records the order of calls: "first", "second", "common".
type secondCalls struct{ order []string }

func (c *secondCalls) count(name string) int {
	return len(slices.DeleteFunc(slices.Clone(c.order), func(s string) bool { return s != name }))
}

func (c *secondCalls) index(name string) int { return slices.Index(c.order, name) }

type secondOptions struct {
	extractor  DocumentExtractor
	common     func(qualification.ModelRequest) []qualification.ModelFinding
	withSecond bool
}

func newSecondStage(calls *secondCalls, first, second stageAnswer, o secondOptions) *QualificationManager {
	model := qualificationModelFunc(func(
		_ context.Context, req qualification.ModelRequest,
	) ([]qualification.ModelFinding, qualification.ModelUsage, error) {

		if req.Criteria[0] == entities.QualificationSoftware {
			calls.order = append(calls.order, pathCommon)
			if o.common != nil {
				return o.common(req), qualification.ModelUsage{}, nil
			}
		}
		return nil, qualification.ModelUsage{}, nil
	})
	classifier := subjectClassifierFunc(func(
		_ context.Context, req qualification.ModelRequest,
	) ([]qualification.ModelFinding, qualification.ModelUsage, error) {

		calls.order = append(calls.order, "first")
		findings, err := first(req)
		return findings, qualification.ModelUsage{}, err
	})
	options := []QualificationOption{WithSubjectFirst(classifier)}
	if o.withSecond {
		options = append(options, WithSubjectSecondStage(subjectVerifierFunc(func(
			_ context.Context, req qualification.ModelRequest,
		) ([]qualification.ModelFinding, qualification.ModelUsage, error) {

			calls.order = append(calls.order, "second")
			findings, err := second(req)
			return findings, qualification.ModelUsage{Model: "second-model"}, err
		})))
	}
	return NewQualificationManager(nil, o.extractor, model, "test", slog.New(slog.DiscardHandler), options...)
}

func secondStageManager(calls *secondCalls, first, second stageAnswer) *QualificationManager {
	return newSecondStage(calls, first, second, secondOptions{withSecond: true})
}

func TestSubjectSecondStageRules(t *testing.T) {
	const wrongQuote = "Поставка канцелярских товаров"
	failing := func(qualification.ModelRequest) ([]qualification.ModelFinding, error) {
		return nil, errors.New("second stage failure")
	}
	mixedNo := func(req qualification.ModelRequest) ([]qualification.ModelFinding, error) {
		findings := subjectFinding(req, entities.QualificationNo, roofingName)
		findings[0].Mixed = true
		return findings, nil
	}
	empty := func(qualification.ModelRequest) ([]qualification.ModelFinding, error) { return nil, nil }
	for _, tc := range []struct {
		name         string
		first        stageAnswer
		second       stageAnswer
		wantVerdict  entities.QualificationVerdict
		wantDispute  bool
		wantCommon   bool
		wantModelErr bool
	}{
		{"yes then no is a dispute", answerWith(entities.QualificationYes, roofingName),
			answerWith(entities.QualificationNo, roofingName), entities.QualificationUnknown, true, true, false},
		{"yes then no with a rejected quote keeps yes", answerWith(entities.QualificationYes, roofingName),
			answerWith(entities.QualificationNo, wrongQuote), entities.QualificationYes, false, false, false},
		{"yes then yes", answerWith(entities.QualificationYes, roofingName),
			answerWith(entities.QualificationYes, roofingName), entities.QualificationYes, false, false, false},
		{"yes then unknown", answerWith(entities.QualificationYes, roofingName),
			answerWith(entities.QualificationUnknown, ""), entities.QualificationYes, false, false, false},
		{"yes then mixed no", answerWith(entities.QualificationYes, roofingName), mixedNo,
			entities.QualificationYes, false, false, false},
		{"yes then error is fail-open", answerWith(entities.QualificationYes, roofingName), failing,
			entities.QualificationYes, false, false, false},
		{"yes then deadline is fail-open", answerWith(entities.QualificationYes, roofingName),
			func(qualification.ModelRequest) ([]qualification.ModelFinding, error) {
				return nil, context.DeadlineExceeded
			}, entities.QualificationYes, false, false, false},
		{"yes then empty answer", answerWith(entities.QualificationYes, roofingName), empty,
			entities.QualificationYes, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls secondCalls
			m := secondStageManager(&calls, tc.first, tc.second)
			got, retry := m.qualifyUnit(t.Context(), roofingInput("1"), nil)
			require.False(t, retry, "the second stage never makes a model error")
			require.Equal(t, 1, calls.count("first"))
			require.Equal(t, 1, calls.count("second"))
			check := got.Conditions[0]
			require.Equal(t, tc.wantVerdict, check.Verdict)
			require.NotEqual(t, entities.QualificationModelError, check.ReasonCode)
			require.NotEqual(t, entities.QualificationExcluded, got.State, "the second stage never excludes")
			require.Equal(t, tc.wantCommon, calls.count(pathCommon) == 1,
				"a dispute goes to the common path with documents")
			if tc.wantCommon {
				require.Less(t, calls.index("second"), calls.index(pathCommon),
					"the second stage runs before the common recheck")
			}
			if tc.wantDispute {
				require.Contains(t, check.Note, "Спор ступеней")
				require.Equal(t, entities.QualificationConflictingEvidence, check.ReasonCode)
			} else {
				require.NotContains(t, check.Note, "Спор ступеней")
			}
		})
	}
}

func TestSubjectSecondStageOnlyRunsAfterAnAcceptedYes(t *testing.T) {
	const wrongQuote = "Поставка канцелярских товаров"
	for name, tc := range map[string]struct {
		first       stageAnswer
		wantExclude bool
	}{
		"first unknown":         {answerWith(entities.QualificationUnknown, ""), false},
		"first yes, bad quote":  {answerWith(entities.QualificationYes, wrongQuote), false},
		"first no accepted":     {answerWith(entities.QualificationNo, roofingName), true},
		"first no, bad quote":   {answerWith(entities.QualificationNo, wrongQuote), false},
		"first error":           {func(qualification.ModelRequest) ([]qualification.ModelFinding, error) { return nil, errors.New("down") }, false},
		"first returns nothing": {func(qualification.ModelRequest) ([]qualification.ModelFinding, error) { return nil, nil }, false},
		"first yes, mixed":      {mixedFirst, false},
	} {
		t.Run(name, func(t *testing.T) {
			input := roofingInput("2")
			var calls secondCalls
			m := secondStageManager(&calls, tc.first, answerWith(entities.QualificationNo, roofingName))
			got, _ := m.qualifyUnit(t.Context(), input, nil)
			require.Zero(t, calls.count("second"))
			require.Equal(t, tc.wantExclude, got.State == entities.QualificationExcluded)
		})
	}
}

func mixedFirst(req qualification.ModelRequest) ([]qualification.ModelFinding, error) {
	findings := subjectFinding(req, entities.QualificationUnknown, "")
	findings[0].Mixed = true // the real classifier turns a mixed answer into unknown
	return findings, nil
}

func TestSubjectSecondStageNeverRunsForProcurementsOverTheLotLimit(t *testing.T) {
	var calls secondCalls
	m := newSecondStage(&calls, answerWith(entities.QualificationYes, roofingName),
		answerWith(entities.QualificationNo, roofingName), secondOptions{withSecond: true})
	_, _ = m.qualify(t.Context(), multiLotInput("90", subjectFirstMaxLots+1))
	require.Zero(t, calls.count("first"))
	require.Zero(t, calls.count("second"))
}

// The dispute note replaces the first-stage "yes" note and quotes: whatever the common path
// answers later (here unknown), no first-stage claim about software is left in the reason.
func TestSubjectSecondStageDisputeDropsTheFirstStageClaim(t *testing.T) {
	var calls secondCalls
	m := secondStageManager(&calls, answerWith(entities.QualificationYes, roofingName),
		answerWith(entities.QualificationNo, roofingName))
	got, retry := m.qualifyUnit(t.Context(), roofingInput("9"), nil)
	require.False(t, retry)
	require.Equal(t, 1, calls.count(pathCommon))
	check := got.Conditions[0]
	require.Equal(t, entities.QualificationUnknown, check.Verdict)
	require.Contains(t, check.Note, "Спор ступеней")
	require.NotContains(t, check.Note, "Модель определила предмет как ПО")
	require.Empty(t, check.Evidence, "the quotes of the first-stage yes are dropped")
	require.Equal(t, entities.QualificationSubjectFallback, check.Path, "the dispute result keeps its cascade marks")
}

// After a dispute the lot may still be excluded, but only when the common path with the lot
// documents read gives a verified "no" itself: the same outcome as for the control group.
func TestSubjectSecondStageDisputeExcludesOnlyThroughACommonNo(t *testing.T) {
	input := subjectFirstInputWithDocument("10")
	input.Card.Title = roofingName // a concrete subject: the common "no" quotes the title
	input.Card.Lots[0].Items[0].Name = roofingName
	extractor := qualificationDocumentExtractor(func(
		_ context.Context, file entities.QualificationDocument,
	) (qualification.DocumentText, error) {

		return qualification.DocumentText{File: file, Text: "Кровля, стропила", Limited: false}, nil
	})
	var calls secondCalls
	m := newSecondStage(&calls, answerWith(entities.QualificationYes, roofingName),
		answerWith(entities.QualificationNo, roofingName),
		secondOptions{withSecond: true, extractor: extractor, common: commonNoByTitle})
	got, retry := m.qualifyUnit(t.Context(), input, make(map[string]qualification.DocumentText))
	require.False(t, retry)
	require.Equal(t, []string{"first", "second", pathCommon}, calls.order[:3])
	require.Equal(t, entities.QualificationNo, got.Conditions[0].Verdict)
	require.Equal(t, entities.QualificationExcluded, got.State, "excluded by the common path, not by the second stage")

	// without a common "no" the same dispute never excludes
	var other secondCalls
	m = newSecondStage(&other, answerWith(entities.QualificationYes, roofingName),
		answerWith(entities.QualificationNo, roofingName),
		secondOptions{withSecond: true, extractor: extractor})
	got, _ = m.qualifyUnit(t.Context(), input, make(map[string]qualification.DocumentText))
	require.NotEqual(t, entities.QualificationExcluded, got.State)
}

func TestSubjectSecondStageDisputeStaysUnknownWithUnreadDocuments(t *testing.T) {
	for name, tc := range map[string]struct {
		text    string
		limited bool
	}{
		"unread specification": {"", true},
		"fully read":           {"Кровля, стропила", false},
	} {
		t.Run(name, func(t *testing.T) {
			input := subjectFirstInputWithDocument("3")
			input.Card.Lots[0].Items[0].Name = roofingName
			extractor := qualificationDocumentExtractor(func(
				_ context.Context, file entities.QualificationDocument,
			) (qualification.DocumentText, error) {

				return qualification.DocumentText{File: file, Text: tc.text, Limited: tc.limited}, nil
			})
			var calls secondCalls
			m := newSecondStage(&calls, answerWith(entities.QualificationYes, roofingName),
				answerWith(entities.QualificationNo, roofingName),
				secondOptions{withSecond: true, extractor: extractor})
			got, retry := m.qualifyUnit(t.Context(), input, make(map[string]qualification.DocumentText))
			require.False(t, retry)
			require.Equal(t, 1, calls.count("second"))
			require.NotEqual(t, entities.QualificationExcluded, got.State)
			require.Equal(t, entities.QualificationUnknown, got.Conditions[0].Verdict)
			require.Equal(t, 1, calls.count(pathCommon))
		})
	}
}

func TestSubjectSecondStageKeepsTheQuoteRulesOfTheFirstStage(t *testing.T) {
	t.Run("software marker anywhere in the lot text rejects the no", func(t *testing.T) {
		input := roofingInput("4")
		input.Card.Lots[0].Items[0].Description = "Лицензия на программное обеспечение для расчёта кровли"
		var calls secondCalls
		m := secondStageManager(&calls, answerWith(entities.QualificationYes, roofingName),
			answerWith(entities.QualificationNo, roofingName))
		got, retry := m.qualifyUnit(t.Context(), input, nil)
		require.False(t, retry)
		require.Equal(t, 1, calls.count("second"))
		require.Equal(t, entities.QualificationYes, got.Conditions[0].Verdict, "no accepted quote, no dispute")
		require.Zero(t, calls.count(pathCommon))
	})
	t.Run("a quote shorter than the floor is not accepted", func(t *testing.T) {
		var calls secondCalls
		m := secondStageManager(&calls, answerWith(entities.QualificationYes, roofingName),
			answerWith(entities.QualificationNo, "Кров"))
		got, _ := m.qualifyUnit(t.Context(), roofingInput("5"), nil)
		require.Equal(t, entities.QualificationYes, got.Conditions[0].Verdict)
	})
}

func TestSubjectSecondStageTakesOnlyTheSubjectCondition(t *testing.T) {
	build := func(withSecond bool) (entities.QualificationAdmission, *secondCalls) {
		input := roofingInput("6")
		input.Card.Lots[0].Subject = "Кровельные работы по адресу Ленина 1"
		var calls secondCalls
		m := newSecondStage(&calls, answerWith(entities.QualificationYes, roofingName),
			answerWith(entities.QualificationNo, "Кровельные работы по адресу Ленина 1"),
			secondOptions{withSecond: withSecond})
		got, _ := m.qualifyUnit(t.Context(), input, nil)
		return got, &calls
	}
	without, _ := build(false)
	with, calls := build(true)
	require.Equal(t, 1, calls.count("second"))
	require.Equal(t, without.Conditions[1:], with.Conditions[1:], "the other conditions never see the second stage")
	for _, check := range with.Conditions[1:] {
		for _, evidence := range check.Evidence {
			require.NotContains(t, evidence.Source, "card.lot.subject")
		}
	}
}

func TestSubjectSecondStageOffIsIdenticalToFirstStage(t *testing.T) {
	for _, first := range []stageAnswer{
		answerWith(entities.QualificationUnknown, ""),
		answerWith(entities.QualificationYes, roofingName),
		answerWith(entities.QualificationNo, roofingName),
	} {
		var calls secondCalls
		want, wantRetry := newSecondStage(&calls, first, nil, secondOptions{}).
			qualifyUnit(t.Context(), roofingInput("7"), nil)
		var nilCalls secondCalls
		m := newSecondStage(&nilCalls, first, nil, secondOptions{})
		WithSubjectSecondStage(nil)(m)
		got, retry := m.qualifyUnit(t.Context(), roofingInput("7"), nil)
		require.Equal(t, want, got)
		require.Equal(t, wantRetry, retry)
		require.Equal(t, calls.order, nilCalls.order)
	}
}

func TestSubjectSecondStageNeedsTheSubjectFirstStage(t *testing.T) {
	var spy int
	verifier := subjectVerifierFunc(func(
		context.Context, qualification.ModelRequest,
	) ([]qualification.ModelFinding, qualification.ModelUsage, error) {

		spy++
		return nil, qualification.ModelUsage{}, nil
	})
	model := qualificationModelFunc(func(
		context.Context, qualification.ModelRequest,
	) ([]qualification.ModelFinding, qualification.ModelUsage, error) {

		return nil, qualification.ModelUsage{}, nil
	})
	log := slog.New(slog.DiscardHandler)
	want, _ := NewQualificationManager(nil, nil, model, "test", log).qualifyUnit(t.Context(), roofingInput("8"), nil)
	got, _ := NewQualificationManager(nil, nil, model, "test", log, WithSubjectSecondStage(verifier)).
		qualifyUnit(t.Context(), roofingInput("8"), nil)
	require.Zero(t, spy)
	require.Equal(t, want, got)
}

func TestSubjectSecondStageBudgetCountsItsTimeout(t *testing.T) {
	// The first and the second stage take up to 120 s each and the lease must also hold the four common
	// assessments of the lot (software, price, submission, SMB) of 120 s each.
	for name, tc := range map[string]struct {
		left       time.Duration
		wantFirst  int
		wantSecond int
	}{
		"fits the common calls but not the second stage": {650 * time.Second, 0, 0},
		"fits all of them": {730 * time.Second, 1, 1},
	} {
		t.Run(name, func(t *testing.T) {
			var calls secondCalls
			m := newSecondStage(&calls, answerWith(entities.QualificationYes, roofingName),
				answerWith(entities.QualificationYes, roofingName), secondOptions{withSecond: true})
			m.subject = timedClassifier{m.subject.(subjectClassifierFunc), 120 * time.Second}
			m.second = timedVerifier{m.second.(subjectVerifierFunc), 120 * time.Second}
			m.commonBudget = 120 * time.Second
			ctx, cancel := context.WithTimeout(t.Context(), tc.left)
			defer cancel()
			m.qualifyUnit(ctx, roofingInput("9"), nil)
			require.Equal(t, tc.wantFirst, calls.count("first"))
			require.Equal(t, tc.wantSecond, calls.count("second"))
		})
	}
}

type timedVerifier struct {
	subjectVerifierFunc

	timeout time.Duration
}

func (v timedVerifier) Info() qualification.SubjectInfo {
	return qualification.SubjectInfo{CallTimeout: v.timeout}
}

func TestSubjectSecondStageIsSkippedWhenTheLeaseNoLongerFitsTheRecheck(t *testing.T) {
	const timeout = 100 * time.Millisecond
	var calls secondCalls
	m := newSecondStage(&calls, nil, answerWith(entities.QualificationNo, roofingName),
		secondOptions{withSecond: true})
	m.subject = timedClassifier{subjectClassifierFunc(func(
		_ context.Context, req qualification.ModelRequest,
	) ([]qualification.ModelFinding, qualification.ModelUsage, error) {

		calls.order = append(calls.order, "first")
		time.Sleep(650 * time.Millisecond) // the lease shrinks while the first call runs
		return subjectFinding(req, entities.QualificationYes, roofingName), qualification.ModelUsage{}, nil
	}), timeout}
	m.second = timedVerifier{m.second.(subjectVerifierFunc), timeout}
	m.commonBudget = timeout
	ctx, cancel := context.WithTimeout(t.Context(), 800*time.Millisecond)
	defer cancel()
	got, retry := m.qualifyUnit(ctx, roofingInput("10"), nil)
	require.False(t, retry)
	require.Equal(t, 1, calls.count("first"))
	require.Zero(t, calls.count("second"), "second + common no longer fit before the deadline")
	require.Equal(t, entities.QualificationYes, got.Conditions[0].Verdict)
}

func TestSubjectSecondStageLogsTheOutcomeWithoutText(t *testing.T) {
	var out bytes.Buffer
	var calls secondCalls
	m := secondStageManager(&calls, answerWith(entities.QualificationYes, roofingName),
		answerWith(entities.QualificationNo, roofingName))
	m.log = slog.New(slog.NewJSONHandler(&out, nil))
	m.qualifyUnit(t.Context(), roofingInput("11"), nil)
	var found map[string]any
	for _, line := range bytes.Split(bytes.TrimSpace(out.Bytes()), []byte("\n")) {
		var record map[string]any
		require.NoError(t, json.Unmarshal(line, &record))
		if record["msg"] == "qualification subject second stage" {
			found = record
		}
	}
	require.NotNil(t, found)
	require.Equal(t, "subject-second", found["path"])
	require.Equal(t, "tektorg:11", found["key"])
	require.Equal(t, "1", found["lot"])
	require.Equal(t, "yes", found["first_verdict"])
	require.Equal(t, "no", found["verdict"])
	require.Equal(t, true, found["accepted"])
	require.Equal(t, false, found["veto"])
	require.Equal(t, "dispute", found["outcome"])
	require.Equal(t, "second-model", found["model"])
	require.Equal(t, "second-model", found["subject_second_model"])
	require.Equal(t, "second-v-1", found["subject_second_version"])
	require.Contains(t, found, "elapsed")
	require.Contains(t, found, "prompt_tokens")
	require.Contains(t, found, "quote_rejected")
	require.NotContains(t, out.String(), "Кровельные", "no lot text in logs")
}

func TestSubjectSecondStageLogsARejectedQuote(t *testing.T) {
	var out bytes.Buffer
	var calls secondCalls
	m := secondStageManager(&calls, answerWith(entities.QualificationYes, roofingName),
		answerWith(entities.QualificationNo, "Поставка канцелярских товаров"))
	m.log = slog.New(slog.NewJSONHandler(&out, nil))
	m.qualifyUnit(t.Context(), roofingInput("12"), nil)
	var found map[string]any
	for _, line := range bytes.Split(bytes.TrimSpace(out.Bytes()), []byte("\n")) {
		var record map[string]any
		require.NoError(t, json.Unmarshal(line, &record))
		if record["msg"] == "qualification subject second stage" {
			found = record
		}
	}
	require.NotNil(t, found)
	require.Equal(t, false, found["accepted"])
	require.Equal(t, "first_stage", found["outcome"])
	require.Equal(t, "nomatch", found["quote_rejected"])
}

// A lot named only by its own subject has no fragments for the common path, so the recheck leaves
// early: the dispute must still carry the first-stage cascade marks.
func TestSubjectSecondStageDisputeWithoutCommonFragmentsKeepsTheMarks(t *testing.T) {
	input := roofingInput("11")
	input.Card.Title = ""
	input.Card.Lots[0].Items = nil
	input.Card.Lots[0].Subject = roofingName
	answer := func(verdict entities.QualificationVerdict) stageAnswer {
		return func(req qualification.ModelRequest) ([]qualification.ModelFinding, error) {
			require.Len(t, req.Evidence.Fragments, 1, "only the added lot subject is readable")
			return []qualification.ModelFinding{{
				Code: entities.QualificationSoftware, Verdict: verdict, LotID: req.LotID, Reason: "тест",
				Origin:   qualification.OriginSubjectFirst,
				Evidence: []qualification.ModelCitation{{ID: req.Evidence.Fragments[0].ID, Quote: roofingName}},
			}}, nil
		}
	}
	var calls secondCalls
	m := secondStageManager(&calls, answer(entities.QualificationYes), answer(entities.QualificationNo))
	got, retry := m.qualifyUnit(t.Context(), input, nil)
	require.False(t, retry)
	require.Equal(t, []string{"first", "second"}, calls.order, "no common call: the lot has no fragments for it")
	check := got.Conditions[0]
	require.Equal(t, entities.QualificationUnknown, check.Verdict)
	require.Contains(t, check.Note, "Спор ступеней")
	require.Equal(t, entities.QualificationSubjectFirst, check.Path)
	require.Equal(t, "first-v-1", check.SubjectVersion)
	require.NotEmpty(t, check.SubjectVersion)
}
