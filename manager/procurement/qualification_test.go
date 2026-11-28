package procurement

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/qualification"
	"git.limits.run/ksg/ai_forge/backend/storage"
)

type qualificationDocumentExtractor func(context.Context, entities.QualificationDocument) (qualification.DocumentText, error)

func (f qualificationDocumentExtractor) Extract(
	ctx context.Context, doc entities.QualificationDocument,
) (qualification.DocumentText, error) {

	return f(ctx, doc)
}

func TestQualificationReadsDocumentsBeforeAdmitting(t *testing.T) {
	price := "900000"
	smbOnly := false
	doc := entities.QualificationDocument{
		File:   entities.ProcurementFile{Name: "notice.docx"},
		State:  qualificationDocumentReady,
		Object: &entities.ProcurementObject{SHA256: "test"},
	}
	input := entities.QualificationInput{
		CardVersion: "v1",
		Card: entities.ProcurementCard{
			ProcurementSummary: entities.ProcurementSummary{
				Title:  "Поставка программного обеспечения для резервного копирования",
				Status: entities.ProcurementStatusOpen, InitialPrice: &price,
			},
			Currency: "RUB", SmallFirms: &smbOnly,
			Properties: map[string]string{"Состав заявки": "Только коммерческое предложение"},
		},
		Documents: []entities.QualificationDocument{doc},
	}
	for _, tc := range []struct {
		name, text  string
		limited     bool
		needsReview bool
	}{
		{"consistent attachment", "НМЦ: 900 000 руб.", false, false},
		{"conflict in attachment", "НМЦ: 1 200 000 руб.", false, true},
		{"incomplete attachment", "", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			extractor := qualificationDocumentExtractor(func(
				_ context.Context, file entities.QualificationDocument,
			) (qualification.DocumentText, error) {

				calls++
				return qualification.DocumentText{File: file, Text: tc.text, Limited: tc.limited}, nil
			})
			log := slog.New(slog.DiscardHandler)
			manager := NewQualificationManager(nil, extractor, nil, "test", log)
			result, retry := manager.qualifyUnit(t.Context(), input, make(map[string]qualification.DocumentText))
			require.Equal(t, 1, calls)
			require.False(t, retry)
			require.Equal(t, entities.QualificationAdmitted, result.State)
			require.Equal(t, tc.needsReview, result.NeedsReview)
		})
	}
}

type qualificationReadStore struct {
	storage.ProcurementQualification

	input entities.QualificationInput
	saved []entities.QualificationAdmission
}

func (s qualificationReadStore) ReadQualification(
	context.Context, entities.ProcurementKey, string,
) (entities.QualificationInput, []entities.QualificationAdmission, error) {

	return s.input, s.saved, nil
}

func TestQualificationChecksContradictionsBeforeExcluding(t *testing.T) {
	for _, tc := range []struct {
		name, price, text string
		onlySMB           bool
		index             int
	}{
		{"NMC", "1200000", "НМЦ: 900 000 руб.", false, 1},
		{"SMB", "900000", "Участие открыто для всех поставщиков.", true, 3},
		{"opposite SMB", "900000", "Участие только для субъектов малого и среднего предпринимательства.", false, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := entities.QualificationInput{
				CardVersion: "card-v1",
				Card: entities.ProcurementCard{
					ProcurementSummary: entities.ProcurementSummary{
						Title: "Поставка программного обеспечения", Status: entities.ProcurementStatusOpen,
						InitialPrice: &tc.price,
					},
					Currency: "RUB", SmallFirms: &tc.onlySMB,
					Properties: map[string]string{"Состав заявки": "Только коммерческое предложение"},
				},
				Documents: []entities.QualificationDocument{
					{File: entities.ProcurementFile{ID: "document-1", Name: "notice.txt"},
						State: qualificationDocumentReady, Object: &entities.ProcurementObject{SHA256: "doc-v1"}},
				},
			}
			extractor := qualificationDocumentExtractor(func(
				_ context.Context, file entities.QualificationDocument,
			) (qualification.DocumentText, error) {

				return qualification.DocumentText{File: file, Text: tc.text}, nil
			})
			m := NewQualificationManager(nil, extractor, nil, "test", slog.New(slog.DiscardHandler))
			result, retry := m.qualifyUnit(t.Context(), input, make(map[string]qualification.DocumentText))
			require.False(t, retry)
			require.Equal(t, entities.QualificationAdmitted, result.State)
			require.True(t, result.NeedsReview)
			require.Equal(t, entities.QualificationUnknown, result.Conditions[tc.index].Verdict)
			require.Len(t, result.Conditions[tc.index].Evidence, 2)
			check := result.Conditions[tc.index]
			require.Equal(t, entities.QualificationConflictingEvidence, check.ReasonCode)
			require.Equal(t, "card-v1", check.Evidence[0].Version)
			require.Equal(t, "document-1", check.Evidence[1].FileID)
			require.Equal(t, "doc-v1", check.Evidence[1].Version)
		})
	}
}

func TestUnprocessedCardStaysOnReview(t *testing.T) {
	for _, version := range []string{"", "card-v2"} {
		price := "1200000"
		input := entities.QualificationInput{
			CardVersion: version,
			Card: entities.ProcurementCard{
				ProcurementSummary: entities.ProcurementSummary{
					Status: entities.ProcurementStatusOpen, InitialPrice: &price,
				},
				Currency: "RUB",
			},
		}
		store := qualificationReadStore{input: input}
		m := NewQualificationManager(store, nil, nil, "test", slog.New(slog.DiscardHandler))
		got, err := m.GetQualification(t.Context(), input.Key)
		require.NoError(t, err)
		require.Len(t, got, 1)
		require.Equal(t, entities.QualificationReview, got[0].State)
		require.Equal(t, entities.QualificationNone, got[0].Selection)
		require.Equal(t, entities.QualificationEvaluationPending, got[0].EvaluationState)
	}
}

func TestQualificationReadsHistoricalPartialMatrix(t *testing.T) {
	store := qualificationReadStore{saved: []entities.QualificationAdmission{
		{State: entities.QualificationAdmitted, Selection: entities.QualificationFull,
			Conditions: []entities.QualificationCheck{
				{
					Code:    entities.QualificationSoftware,
					Verdict: entities.QualificationYes,
					Note:    "Подтверждена лицензия.",
				},
			}},
	}}
	m := NewQualificationManager(store, nil, nil, "test", slog.New(slog.DiscardHandler))
	got, err := m.GetQualification(t.Context(), entities.ProcurementKey{})
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Len(t, got[0].Conditions, 4)
	require.Equal(t, entities.QualificationReview, got[0].State)
	require.Equal(t, entities.QualificationNone, got[0].Selection)
	for _, condition := range got[0].Conditions {
		require.NotEmpty(t, condition.Note)
	}
}

func TestQualificationDistinguishesEvidenceGapsAndModelFailures(t *testing.T) {
	for _, tc := range []struct {
		name, text, quote string
		tail              string
		limited, failed   bool
		want              entities.QualificationReasonCode
	}{
		{
			name: "model error", text: "Текст приложения", failed: true, want: entities.QualificationModelError,
		},
		{
			name: "unavailable source", limited: true, want: entities.QualificationIncompleteSource,
		},
		{
			name: "long evidence reaches the model", failed: true,
			text: strings.Repeat("Вводные сведения. ", 4000) + "\nПоследнее условие в приложении.",
			tail: "Последнее условие в приложении.",
			want: entities.QualificationModelError,
		},
		{
			name: "unverified finding", text: "Текст приложения", quote: "Цитата отсутствует в источнике.",
			want: entities.QualificationUnverifiedFinding,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := entities.QualificationInput{
				CardVersion: "v1",
				Card: entities.ProcurementCard{
					ProcurementSummary: entities.ProcurementSummary{
						Title: "Поставка программного обеспечения", Status: entities.ProcurementStatusOpen,
					},
				},
				Documents: []entities.QualificationDocument{
					{File: entities.ProcurementFile{ID: "doc", Name: "notice.txt"},
						State: qualificationDocumentReady, Object: &entities.ProcurementObject{SHA256: "doc-v1"}},
				},
			}
			extractor := qualificationDocumentExtractor(func(
				_ context.Context, file entities.QualificationDocument,
			) (qualification.DocumentText, error) {

				return qualification.DocumentText{File: file, Text: tc.text, Limited: tc.limited}, nil
			})
			model := qualificationModelFunc(func(
				_ context.Context, req qualification.ModelRequest,
			) ([]qualification.ModelFinding, qualification.ModelUsage, error) {

				require.Len(t, req.Criteria, 1)
				if tc.tail != "" {
					require.True(t, req.Evidence.Complete)
					require.NotEmpty(t, req.Evidence.Fragments)
					require.Contains(t, req.Evidence.Fragments[len(req.Evidence.Fragments)-1].Text, tc.tail)
				}
				if tc.failed {
					return nil, qualification.ModelUsage{}, errors.New("fake model failure")
				}
				if tc.quote == "" || req.Criteria[0] != entities.QualificationSMB {
					return nil, qualification.ModelUsage{}, nil
				}
				return []qualification.ModelFinding{
					{Code: entities.QualificationSMB, Verdict: entities.QualificationYes, LotID: req.LotID,
						Evidence: []qualification.ModelCitation{{ID: "e2", Quote: tc.quote}}},
				}, qualification.ModelUsage{}, nil
			})
			m := NewQualificationManager(nil, extractor, model, "test", slog.New(slog.DiscardHandler))
			got, retry := m.qualifyUnit(t.Context(), input, make(map[string]qualification.DocumentText))
			require.Equal(t, entities.QualificationAdmitted, got.State)
			require.True(t, got.NeedsReview)
			require.Equal(t, tc.failed, retry)
			require.Equal(t, entities.QualificationYes, got.Conditions[0].Verdict)
			require.Equal(t, tc.want, got.Conditions[3].ReasonCode)
		})
	}
}

type qualificationModelFunc func(context.Context, qualification.ModelRequest) (
	[]qualification.ModelFinding, qualification.ModelUsage, error,
)

func (f qualificationModelFunc) Assess(
	ctx context.Context, req qualification.ModelRequest,
) ([]qualification.ModelFinding, qualification.ModelUsage, error) {

	return f(ctx, req)
}

func TestQualificationSkipsExternalCallsBeforeImportCompletes(t *testing.T) {
	for _, tc := range []struct {
		name, state string
		evaluation  entities.QualificationEvaluationState
	}{
		{"attachment still loading", "pending", entities.QualificationEvaluationPending},
		{"attachment cannot be found yet", "missing", entities.QualificationEvaluationPending},
		{"attachment unavailable at source", "unavailable", entities.QualificationEvaluationCurrent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := entities.QualificationInput{
				CardVersion: "card-v1",
				Card: entities.ProcurementCard{
					ProcurementSummary: entities.ProcurementSummary{
						Title: "Поставка программного обеспечения", Status: entities.ProcurementStatusOpen,
					},
				},
				Documents: []entities.QualificationDocument{
					{File: entities.ProcurementFile{ID: "one"}, State: qualificationDocumentReady,
						Object: &entities.ProcurementObject{SHA256: "doc-v1"}},
					{File: entities.ProcurementFile{ID: "two"}, State: tc.state},
				},
			}
			extractions, modelCalls := 0, 0
			extractor := qualificationDocumentExtractor(func(
				_ context.Context, doc entities.QualificationDocument,
			) (qualification.DocumentText, error) {

				extractions++
				return qualification.DocumentText{File: doc, Text: "Текст приложения"}, nil
			})
			model := qualificationModelFunc(func(
				context.Context, qualification.ModelRequest,
			) ([]qualification.ModelFinding, qualification.ModelUsage, error) {

				modelCalls++
				return nil, qualification.ModelUsage{}, nil
			})
			m := NewQualificationManager(nil, extractor, model, "test", slog.New(slog.DiscardHandler))
			got, retry := m.qualifyUnit(t.Context(), input, make(map[string]qualification.DocumentText))
			if tc.evaluation == entities.QualificationEvaluationPending {
				require.Zero(t, modelCalls)
				require.Zero(t, extractions)
				require.Equal(t, entities.QualificationReview, got.State)
			} else {
				require.Equal(t, 3, modelCalls)
				require.Equal(t, entities.QualificationAdmitted, got.State)
				require.True(t, got.NeedsReview)
			}
			require.False(t, retry)
			require.Equal(t, tc.evaluation, got.EvaluationState)
		})
	}
}

func TestQualificationChecksLotDocumentAgainstRoseltorgProcedureSubject(t *testing.T) {
	const repair = "Ремонт систем пожарной сигнализации"
	for _, tc := range []struct {
		name, subject, document string
		limited                 bool
		want                    entities.QualificationReasonCode
	}{
		{"license to an unfamiliar product", repair, "Предмет закупки: Лицензия Киберщит 1", false,
			entities.QualificationConflictingEvidence},
		{"lot work contradicts common software subject", "Поставка программного обеспечения",
			"Предмет закупки: Ремонт кровель", false, entities.QualificationConflictingEvidence},
		{"unread lot specification", repair, "", true, entities.QualificationIncompleteSource},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := entities.QualificationInput{
				CardVersion: "card-v1",
				Card: entities.ProcurementCard{
					ProcurementSummary: entities.ProcurementSummary{
						Key:   entities.ProcurementKey{Source: "roseltorg", ExternalID: "B2011261653551/1"},
						Title: "Юг. Сочи", Number: "B2011261653551", Status: entities.ProcurementStatusOpen,
					},
					Lots: []entities.ProcurementLot{{ID: "1", Subject: "Юг. Сочи"}},
					Properties: map[string]string{
						"Информация о процедуре": "Номер процедуры B2011261653551 Наименование процедуры " +
							tc.subject + " Торговая секция Росэлторг.Бизнес",
					},
				},
				Documents: []entities.QualificationDocument{
					{File: entities.ProcurementFile{ID: "spec", LotID: "1", Name: "spec.pdf"},
						Object: &entities.ProcurementObject{SHA256: "document-v1"}, State: qualificationDocumentReady},
				},
			}
			extractor := qualificationDocumentExtractor(func(
				_ context.Context, doc entities.QualificationDocument,
			) (qualification.DocumentText, error) {

				return qualification.DocumentText{File: doc, Text: tc.document, Limited: tc.limited}, nil
			})
			m := NewQualificationManager(nil, extractor, nil, "test", slog.New(slog.DiscardHandler))
			decision, retry := m.qualifyUnit(t.Context(), input, make(map[string]qualification.DocumentText))
			require.False(t, retry)
			require.Equal(t, entities.QualificationAdmitted, decision.State)
			require.True(t, decision.NeedsReview)
			check := decision.Conditions[0]
			require.Equal(t, entities.QualificationUnknown, check.Verdict)
			require.Equal(t, tc.want, check.ReasonCode)
			require.Equal(t, "card.procedure_subject", check.Evidence[0].Source)
			if tc.want == entities.QualificationConflictingEvidence {
				require.Len(t, check.Evidence, 2)
				require.Equal(t, "spec", check.Evidence[1].FileID)
			}
		})
	}
}

// qualifyUnit is a test helper: the production code always goes through qualifyScoped.
func (m *QualificationManager) qualifyUnit(
	ctx context.Context, unit entities.QualificationInput, texts map[string]qualification.DocumentText,
) (entities.QualificationAdmission, bool) {

	return m.qualifyScoped(ctx, unit, texts, subjectLotScope{})
}

func (subjectClassifierFunc) Info() qualification.SubjectInfo { return qualification.SubjectInfo{} }

type subjectClassifierFunc func(
	context.Context, qualification.ModelRequest,
) ([]qualification.ModelFinding, qualification.ModelUsage, error)

func (f subjectClassifierFunc) Classify(
	ctx context.Context, req qualification.ModelRequest,
) ([]qualification.ModelFinding, qualification.ModelUsage, error) {

	return f(ctx, req)
}

func subjectFirstInput(source, id string) entities.QualificationInput {
	return entities.QualificationInput{
		Key:         entities.ProcurementKey{Source: source, ExternalID: id},
		CardVersion: "card-v1",
		Card: entities.ProcurementCard{
			ProcurementSummary: entities.ProcurementSummary{
				Title: "Оказание услуг", Status: entities.ProcurementStatusOpen,
			},
			Lots: []entities.ProcurementLot{{ID: "1", Items: []entities.ProcurementItem{
				{Name: "Сопровождение комплекса «Альфа-Учёт»"},
			}}},
		},
	}
}

type subjectFirstCalls struct{ model, subject []string }

func subjectFirstManager(
	calls *subjectFirstCalls, answer func(qualification.ModelRequest) ([]qualification.ModelFinding, error),
) *QualificationManager {

	model := qualificationModelFunc(func(
		_ context.Context, req qualification.ModelRequest,
	) ([]qualification.ModelFinding, qualification.ModelUsage, error) {

		calls.model = append(calls.model, req.Criteria[0])
		return nil, qualification.ModelUsage{}, nil
	})
	subject := subjectClassifierFunc(func(
		_ context.Context, req qualification.ModelRequest,
	) ([]qualification.ModelFinding, qualification.ModelUsage, error) {

		calls.subject = append(calls.subject, req.Criteria[0])
		findings, err := answer(req)
		return findings, qualification.ModelUsage{}, err
	})
	return NewQualificationManager(
		nil, nil, model, "test", slog.New(slog.DiscardHandler), WithSubjectFirst(subject, 100),
	)
}

func subjectFinding(
	req qualification.ModelRequest, verdict entities.QualificationVerdict, quote string,
) []qualification.ModelFinding {

	return []qualification.ModelFinding{{
		Code: entities.QualificationSoftware, Verdict: verdict, LotID: req.LotID, Reason: "тест",
		Origin:   qualification.OriginSubjectFirst,
		Evidence: []qualification.ModelCitation{{ID: "e2", Quote: quote}},
	}}
}

func TestSubjectFirstDisabledKeepsPreviousPath(t *testing.T) {
	input := subjectFirstInput("tektorg", "1")
	var baseline subjectFirstCalls
	base := NewQualificationManager(nil, nil, qualificationModelFunc(func(
		_ context.Context, req qualification.ModelRequest,
	) ([]qualification.ModelFinding, qualification.ModelUsage, error) {

		baseline.model = append(baseline.model, req.Criteria[0])
		return nil, qualification.ModelUsage{}, nil
	}), "test", slog.New(slog.DiscardHandler))
	want, wantRetry := base.qualifyUnit(t.Context(), input, nil)

	for name, option := range map[string]QualificationOption{
		"percent zero":   WithSubjectFirst(subjectClassifierFunc(nil), 0),
		"nil classifier": WithSubjectFirst(nil, 100),
	} {
		t.Run(name, func(t *testing.T) {
			var calls subjectFirstCalls
			model := qualificationModelFunc(func(
				_ context.Context, req qualification.ModelRequest,
			) ([]qualification.ModelFinding, qualification.ModelUsage, error) {

				calls.model = append(calls.model, req.Criteria[0])
				return nil, qualification.ModelUsage{}, nil
			})
			m := NewQualificationManager(nil, nil, model, "test", slog.New(slog.DiscardHandler), option)
			got, retry := m.qualifyUnit(t.Context(), input, nil)
			require.Equal(t, want, got)
			require.Equal(t, wantRetry, retry)
			require.Equal(t, baseline.model, calls.model)
			require.Contains(t, calls.model, entities.QualificationSoftware)
			require.Equal(t, "test", m.version)
		})
	}
}

func TestSubjectFirstCanaryUsesSubjectPathForSoftwareOnly(t *testing.T) {
	var calls subjectFirstCalls
	m := subjectFirstManager(&calls, func(req qualification.ModelRequest) ([]qualification.ModelFinding, error) {
		return subjectFinding(req, entities.QualificationYes, "Сопровождение комплекса «Альфа-Учёт»"), nil
	})
	got, retry := m.qualifyUnit(t.Context(), subjectFirstInput("tektorg", "1"), nil)
	require.False(t, retry)
	require.Equal(t, []string{entities.QualificationSoftware}, calls.subject)
	require.NotContains(t, calls.model, entities.QualificationSoftware)
	require.Len(t, calls.model, 3)
	require.Equal(t, entities.QualificationYes, got.Conditions[0].Verdict)
	require.Contains(t, got.Conditions[0].Note, "Модель определила предмет как ПО")
}

func TestSubjectFirstNoNeedsVerbatimQuote(t *testing.T) {
	input := subjectFirstInput("tektorg", "2")
	input.Card.Lots[0].Items[0].Name = "Кровельные работы на здании"
	var calls subjectFirstCalls
	m := subjectFirstManager(&calls, func(req qualification.ModelRequest) ([]qualification.ModelFinding, error) {
		return subjectFinding(req, entities.QualificationNo, "Кровельные работы на здании"), nil
	})
	got, _ := m.qualifyUnit(t.Context(), input, nil)
	require.Equal(t, entities.QualificationExcluded, got.State)
	require.Equal(t, entities.QualificationNo, got.Conditions[0].Verdict)
	require.Empty(t, calls.model, "other criteria are skipped after a confirmed refusal")

	calls = subjectFirstCalls{}
	m = subjectFirstManager(&calls, func(req qualification.ModelRequest) ([]qualification.ModelFinding, error) {
		return subjectFinding(req, entities.QualificationNo, "Поставка канцелярских товаров"), nil
	})
	got, retry := m.qualifyUnit(t.Context(), input, nil)
	require.False(t, retry)
	require.NotEqual(t, entities.QualificationExcluded, got.State)
	require.Equal(t, entities.QualificationUnknown, got.Conditions[0].Verdict)
	require.Equal(t, entities.QualificationUnverifiedFinding, got.Conditions[0].ReasonCode)
}

func TestSubjectFirstErrorIsModelErrorWithRetry(t *testing.T) {
	var calls subjectFirstCalls
	m := subjectFirstManager(&calls, func(qualification.ModelRequest) ([]qualification.ModelFinding, error) {
		return nil, errors.New("subject classifier failure")
	})
	got, retry := m.qualifyUnit(t.Context(), subjectFirstInput("tektorg", "3"), nil)
	require.True(t, retry)
	require.Equal(t, entities.QualificationUnknown, got.Conditions[0].Verdict)
	require.Equal(t, entities.QualificationModelError, got.Conditions[0].ReasonCode)
	require.Len(t, calls.model, 3, "other criteria are still checked")
}

func TestSubjectFirstCanaryIsSelectedByKeyHash(t *testing.T) {
	var inside, outside entities.ProcurementKey
	for i := range 100 {
		key := entities.ProcurementKey{Source: "tektorg", ExternalID: strconv.Itoa(i)}
		if qualification.InCanary(key, 50) && inside.Source == "" {
			inside = key
		}
		if !qualification.InCanary(key, 50) && outside.Source == "" {
			outside = key
		}
	}
	require.NotEmpty(t, inside.Source)
	require.NotEmpty(t, outside.Source)
	for key, wantSubject := range map[entities.ProcurementKey]bool{inside: true, outside: false} {
		var calls subjectFirstCalls
		subject := subjectClassifierFunc(func(
			_ context.Context, req qualification.ModelRequest,
		) ([]qualification.ModelFinding, qualification.ModelUsage, error) {

			calls.subject = append(calls.subject, req.Criteria[0])
			return nil, qualification.ModelUsage{}, nil
		})
		model := qualificationModelFunc(func(
			_ context.Context, req qualification.ModelRequest,
		) ([]qualification.ModelFinding, qualification.ModelUsage, error) {

			calls.model = append(calls.model, req.Criteria[0])
			return nil, qualification.ModelUsage{}, nil
		})
		m := NewQualificationManager(
			nil, nil, model, "test", slog.New(slog.DiscardHandler), WithSubjectFirst(subject, 50),
		)
		m.qualifyUnit(t.Context(), subjectFirstInput(key.Source, key.ExternalID), nil)
		require.Equal(t, wantSubject, len(calls.subject) == 1, key)
		// A stub that decides nothing sends the canary back to the common path.
		require.True(t, slices.Contains(calls.model, entities.QualificationSoftware), key)
	}
}

func TestSubjectFirstLotWithoutSubjectTextTakesPreviousPath(t *testing.T) {
	input := subjectFirstInput("tektorg", "4")
	input.Card.Title = ""
	input.Card.Lots[0].Items = []entities.ProcurementItem{{Name: " "}}
	input.Card.Properties = map[string]string{"Способ закупки": "Запрос предложений"}
	var calls subjectFirstCalls
	m := subjectFirstManager(&calls, func(qualification.ModelRequest) ([]qualification.ModelFinding, error) {
		return nil, errors.New("must not be called")
	})
	_, retry := m.qualifyUnit(t.Context(), input, nil)
	require.False(t, retry)
	require.Empty(t, calls.subject)
	require.Contains(t, calls.model, entities.QualificationSoftware)
}

func TestSubjectFirstLogsOutcome(t *testing.T) {
	var out bytes.Buffer
	var calls subjectFirstCalls
	m := subjectFirstManager(&calls, func(req qualification.ModelRequest) ([]qualification.ModelFinding, error) {
		return subjectFinding(req, entities.QualificationYes, "Сопровождение комплекса «Альфа-Учёт»"), nil
	})
	m.log = slog.New(slog.NewJSONHandler(&out, nil))
	m.qualifyUnit(t.Context(), subjectFirstInput("tektorg", "5"), nil)
	var found map[string]any
	for _, line := range bytes.Split(bytes.TrimSpace(out.Bytes()), []byte("\n")) {
		var record map[string]any
		require.NoError(t, json.Unmarshal(line, &record))
		if record["msg"] == "qualification subject usage" {
			found = record
		}
	}
	require.NotNil(t, found)
	require.Equal(t, "tektorg:5", found["key"])
	require.Equal(t, "1", found["lot"])
	require.Equal(t, "yes", found["verdict"])
	require.Equal(t, false, found["mixed"])
	require.Equal(t, true, found["accepted"])
	require.Equal(t, false, found["veto"])
	require.Contains(t, found, "elapsed")
	require.NotContains(t, out.String(), "Альфа-Учёт", "no lot text in logs")
}

func lotSubjectInput(id string) entities.QualificationInput {
	input := subjectFirstInput("tektorg", id)
	input.Card.Title = "Обслуживание территории комплекса"
	input.Card.Lots[0].Subject = "Поставка программного обеспечения"
	input.Card.Lots[0].Items = nil
	return input
}

func lotSubjectText(set qualification.EvidenceSet) (qualification.EvidenceFragment, bool) {
	for _, fragment := range set.Fragments {
		if fragment.Text == "Поставка программного обеспечения" {
			return fragment, true
		}
	}
	return qualification.EvidenceFragment{}, false
}

func TestSubjectFirstSeesTheNameOfTheSingleLot(t *testing.T) {
	var seen qualification.EvidenceSet
	var calls subjectFirstCalls
	m := subjectFirstManager(&calls, func(req qualification.ModelRequest) ([]qualification.ModelFinding, error) {
		seen = req.Evidence
		return nil, nil
	})
	m.qualifyUnit(t.Context(), lotSubjectInput("10"), nil)
	fragment, found := lotSubjectText(seen)
	require.True(t, found, "the lot name must reach the subject call")
	require.Equal(t, "1", fragment.LotID)
}

func TestSubjectFirstLotNameVetoesNoAndOffKeepsInput(t *testing.T) {
	input := lotSubjectInput("11")
	var calls subjectFirstCalls
	m := subjectFirstManager(&calls, func(req qualification.ModelRequest) ([]qualification.ModelFinding, error) {
		findings := subjectFinding(req, entities.QualificationNo, "Обслуживание территории комплекса")
		findings[0].Evidence[0].ID = "e1"
		return findings, nil
	})
	got, _ := m.qualifyUnit(t.Context(), input, nil)
	require.NotEqual(t, entities.QualificationExcluded, got.State, "software in the lot name vetoes no")
	require.NotEqual(t, entities.QualificationNo, got.Conditions[0].Verdict)

	// Canary off: the common model gets exactly the evidence built before this change.
	var common qualification.EvidenceSet
	off := NewQualificationManager(nil, nil, qualificationModelFunc(func(
		_ context.Context, req qualification.ModelRequest,
	) ([]qualification.ModelFinding, qualification.ModelUsage, error) {

		if req.Criteria[0] == entities.QualificationSoftware {
			common = req.Evidence
		}
		return nil, qualification.ModelUsage{}, nil
	}), "test", slog.New(slog.DiscardHandler))
	off.qualifyUnit(t.Context(), input, nil)
	require.Equal(t, qualification.BuildEvidence(input, nil), common)
	_, found := lotSubjectText(common)
	require.False(t, found)
}

func subjectFirstWithDocument(
	calls *subjectFirstCalls, subjectAnswer func(qualification.ModelRequest) ([]qualification.ModelFinding, error),
	docText string, limited bool,
) *QualificationManager {

	extractor := qualificationDocumentExtractor(func(
		_ context.Context, file entities.QualificationDocument,
	) (qualification.DocumentText, error) {

		return qualification.DocumentText{File: file, Text: docText, Limited: limited}, nil
	})
	model := qualificationModelFunc(func(
		_ context.Context, req qualification.ModelRequest,
	) ([]qualification.ModelFinding, qualification.ModelUsage, error) {

		calls.model = append(calls.model, req.Criteria[0])
		if req.Criteria[0] != entities.QualificationSoftware {
			return nil, qualification.ModelUsage{}, nil
		}
		for _, fragment := range req.Evidence.Fragments {
			if strings.Contains(fragment.Text, "Kaspersky") {
				return []qualification.ModelFinding{{
					Code: entities.QualificationSoftware, Verdict: entities.QualificationYes, LotID: req.LotID,
					Reason: "в документе лицензия", Evidence: []qualification.ModelCitation{{
						ID: fragment.ID, Quote: strings.TrimSpace(fragment.Text),
					}},
				}}, qualification.ModelUsage{}, nil
			}
		}
		return nil, qualification.ModelUsage{}, nil
	})
	subject := subjectClassifierFunc(func(
		_ context.Context, req qualification.ModelRequest,
	) ([]qualification.ModelFinding, qualification.ModelUsage, error) {

		calls.subject = append(calls.subject, req.Criteria[0])
		findings, err := subjectAnswer(req)
		return findings, qualification.ModelUsage{}, err
	})
	return NewQualificationManager(
		nil, extractor, model, "test", slog.New(slog.DiscardHandler), WithSubjectFirst(subject, 100),
	)
}

func subjectFirstInputWithDocument(id string) entities.QualificationInput {
	input := subjectFirstInput("tektorg", id)
	input.Documents = []entities.QualificationDocument{{
		File: entities.ProcurementFile{ID: "tz", Name: "tz.docx", LotID: "1"}, State: qualificationDocumentReady,
		Object: &entities.ProcurementObject{SHA256: "tz"},
	}}
	return input
}

func TestSubjectFirstUndecidedGoesBackToTheCommonPathWithDocuments(t *testing.T) {
	const tz = "Предмет закупки: Лицензия Kaspersky Endpoint Security"
	mixed := func(req qualification.ModelRequest) []qualification.ModelFinding {
		findings := undecidedFindings(req)
		findings[0].Mixed = true
		return findings
	}
	unaccepted := func(req qualification.ModelRequest) []qualification.ModelFinding {
		return subjectFinding(req, entities.QualificationNo, "Поставка канцелярских товаров")
	}
	for name, answer := range map[string]func(qualification.ModelRequest) []qualification.ModelFinding{
		"unknown": undecidedFindings, "mixed": mixed, "unaccepted quote": unaccepted,
	} {
		t.Run(name, func(t *testing.T) {
			var calls subjectFirstCalls
			m := subjectFirstWithDocument(
				&calls,
				func(req qualification.ModelRequest) ([]qualification.ModelFinding, error) {
					return answer(req), nil
				},
				tz,
				false,
			)
			got, retry := m.qualifyUnit(
				t.Context(),
				subjectFirstInputWithDocument("20"),
				make(map[string]qualification.DocumentText),
			)
			require.False(t, retry)
			require.Equal(t, []string{entities.QualificationSoftware}, calls.subject)
			require.Contains(t, calls.model, entities.QualificationSoftware, "the common path rechecks the subject")
			require.Equal(t, entities.QualificationYes, got.Conditions[0].Verdict, "the document names the software")
		})
	}

	t.Run("call error is model_error and not rechecked", func(t *testing.T) {
		var calls subjectFirstCalls
		m := subjectFirstWithDocument(&calls, func(qualification.ModelRequest) ([]qualification.ModelFinding, error) {
			return nil, errors.New("down")
		}, tz, false)
		got, retry := m.qualifyUnit(
			t.Context(),
			subjectFirstInputWithDocument("21"),
			make(map[string]qualification.DocumentText),
		)
		require.True(t, retry)
		require.NotContains(t, calls.model, entities.QualificationSoftware)
		require.Equal(t, entities.QualificationModelError, got.Conditions[0].ReasonCode)
	})
}

func TestSubjectFirstNoIsNotFinalWhenDocumentsAreUnread(t *testing.T) {
	roofing := func(req qualification.ModelRequest) ([]qualification.ModelFinding, error) {
		return subjectFinding(req, entities.QualificationNo, "Кровельные работы на здании"), nil
	}
	for name, tc := range map[string]struct {
		text    string
		limited bool
		want    entities.QualificationState
	}{
		"unread specification":    {"", true, entities.QualificationAdmitted},
		"partly read":             {"Начало документа", true, entities.QualificationAdmitted},
		"fully read, no software": {"Кровля, стропила", false, entities.QualificationExcluded},
	} {
		t.Run(name, func(t *testing.T) {
			input := subjectFirstInputWithDocument("30")
			input.Card.Lots[0].Items[0].Name = "Кровельные работы на здании"
			var calls subjectFirstCalls
			m := subjectFirstWithDocument(&calls, roofing, tc.text, tc.limited)
			got, retry := m.qualifyUnit(t.Context(), input, make(map[string]qualification.DocumentText))
			require.False(t, retry)
			require.Equal(t, tc.want, got.State)
			if tc.want == entities.QualificationAdmitted {
				require.True(t, got.NeedsReview)
				require.Equal(t, entities.QualificationUnknown, got.Conditions[0].Verdict)
				require.Equal(t, entities.QualificationIncompleteSource, got.Conditions[0].ReasonCode)
			}
		})
	}
}

func multiLotInput(id string, lots int) entities.QualificationInput {
	input := subjectFirstInput("tektorg", id)
	input.Card.Properties = map[string]string{"Порядок подачи предложений": "Разрешена подача по отдельным лотам"}
	input.Card.Lots = nil
	for i := range lots {
		number := strconv.Itoa(i + 1)
		input.Card.Lots = append(input.Card.Lots, entities.ProcurementLot{
			ID: number, Subject: "Бумага офисная номер " + number,
			Items: []entities.ProcurementItem{{Name: "Бумага офисная номер " + number}},
		})
	}
	return input
}

func TestSubjectFirstLotLimitKeepsTheLeaseBudget(t *testing.T) {
	for lots, wantSubject := range map[int]int{3: 3, subjectFirstMaxLots: subjectFirstMaxLots, subjectFirstMaxLots + 1: 0} {
		var calls subjectFirstCalls
		m := subjectFirstManager(&calls, func(_ qualification.ModelRequest) ([]qualification.ModelFinding, error) {
			return nil, nil
		})
		results, _ := m.qualify(t.Context(), multiLotInput("40", lots))
		require.Len(t, results, lots)
		require.Len(t, calls.subject, wantSubject, "%d lots", lots)
		// Lots the subject call leaves undecided, or never gets, are checked by the common model.
		require.Equal(t, lots, countOf(calls.model, entities.QualificationSoftware), "%d lots", lots)
	}
}

func countOf(values []string, want string) int {
	count := 0
	for _, value := range values {
		if value == want {
			count++
		}
	}
	return count
}

func TestSubjectFirstBudgetOfTheLeaseDecidesPerLot(t *testing.T) {
	for name, tc := range map[string]struct {
		budget      time.Duration
		wantSubject int
	}{
		"less than two full calls left":      {149 * time.Second, 0},
		"only the last lot fits the reserve": {580 * time.Second, 1},
	} {
		t.Run(name, func(t *testing.T) {
			var calls subjectFirstCalls
			m := subjectFirstManager(&calls, func(_ qualification.ModelRequest) ([]qualification.ModelFinding, error) {
				return nil, nil
			})
			ctx, cancel := context.WithTimeout(t.Context(), tc.budget)
			defer cancel()
			results, retry := m.qualify(ctx, multiLotInput("41", 3))
			require.False(t, retry)
			require.Len(t, results, 3)
			require.Len(t, calls.subject, tc.wantSubject)
			require.Equal(
				t,
				3,
				countOf(calls.model, entities.QualificationSoftware),
				"the common model decides the rest",
			)
		})
	}
}

func TestSubjectFirstExpiredLeaseIsModelErrorAndRetry(t *testing.T) {
	var calls subjectFirstCalls
	m := subjectFirstManager(&calls, func(_ qualification.ModelRequest) ([]qualification.ModelFinding, error) {
		return nil, nil
	})
	ctx, cancel := context.WithTimeout(t.Context(), time.Nanosecond)
	defer cancel()
	time.Sleep(time.Millisecond)
	results, retry := m.qualify(ctx, multiLotInput("42", 3))
	require.True(t, retry)
	require.Empty(t, calls.subject)
	require.Equal(t, entities.QualificationModelError, results[2].Conditions[0].ReasonCode)
}

func logRecords(t *testing.T, out *bytes.Buffer, message string) []map[string]any {
	t.Helper()
	var found []map[string]any
	for _, line := range bytes.Split(bytes.TrimSpace(out.Bytes()), []byte("\n")) {
		if len(line) == 0 {
			continue
		}
		var record map[string]any
		require.NoError(t, json.Unmarshal(line, &record))
		if record["msg"] == message {
			found = append(found, record)
		}
	}
	return found
}

func TestSubjectFirstSkippedLogsLotsAndBudget(t *testing.T) {
	var out bytes.Buffer
	var calls subjectFirstCalls
	m := subjectFirstManager(&calls, func(_ qualification.ModelRequest) ([]qualification.ModelFinding, error) {
		return nil, nil
	})
	m.log = slog.New(slog.NewJSONHandler(&out, nil))
	m.qualify(t.Context(), multiLotInput("43", subjectFirstMaxLots+1))
	skipped := logRecords(t, &out, "qualification subject skipped")
	require.Len(t, skipped, 1, "once per procurement")
	require.Equal(t, "lots", skipped[0]["reason"])
	require.Equal(t, "tektorg:43", skipped[0]["key"])
	require.EqualValues(t, subjectFirstMaxLots+1, skipped[0]["lots"])
	require.EqualValues(t, subjectFirstMaxLots, skipped[0]["limit"])
	require.EqualValues(t, 100, skipped[0]["percent"])
	require.Equal(t, "canary-common", skipped[0]["path"])

	out.Reset()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	m.qualify(ctx, multiLotInput("44", 2))
	skipped = logRecords(t, &out, "qualification subject skipped")
	require.Len(t, skipped, 2)
	require.Equal(t, "budget", skipped[0]["reason"])
	require.Equal(t, "tektorg:44", skipped[0]["key"])
}

func TestNeedsModelSkipsWhatTheOldPathSkips(t *testing.T) {
	unknown := entities.QualificationCheck{Code: entities.QualificationSoftware, Verdict: entities.QualificationUnknown}
	require.True(t, needsModel(unknown, entities.QualificationFacts{}))
	conflict := unknown
	conflict.Conflict = true
	require.False(t, needsModel(conflict, entities.QualificationFacts{}))
	require.False(t, needsModel(unknown, entities.QualificationFacts{MixedSubject: true}))
	decided := unknown
	decided.Verdict = entities.QualificationNo
	require.False(t, needsModel(decided, entities.QualificationFacts{}))
	price := entities.QualificationCheck{Code: entities.QualificationNMC, Verdict: entities.QualificationUnknown}
	require.False(t, needsModel(price, entities.QualificationFacts{PriceAbsent: true}))
}

func subjectFirstFallbackManager(
	subject func(qualification.ModelRequest) ([]qualification.ModelFinding, error),
	common func(qualification.ModelRequest) []qualification.ModelFinding, docText string, limited bool,
) (*QualificationManager, *bytes.Buffer) {

	extractor := qualificationDocumentExtractor(func(
		_ context.Context, file entities.QualificationDocument,
	) (qualification.DocumentText, error) {

		return qualification.DocumentText{File: file, Text: docText, Limited: limited}, nil
	})
	model := qualificationModelFunc(func(
		_ context.Context, req qualification.ModelRequest,
	) ([]qualification.ModelFinding, qualification.ModelUsage, error) {

		if req.Criteria[0] != entities.QualificationSoftware {
			return nil, qualification.ModelUsage{}, nil
		}
		return common(req), qualification.ModelUsage{}, nil
	})
	classifier := subjectClassifierFunc(func(
		_ context.Context, req qualification.ModelRequest,
	) ([]qualification.ModelFinding, qualification.ModelUsage, error) {

		findings, err := subject(req)
		return findings, qualification.ModelUsage{}, err
	})
	var out bytes.Buffer
	return NewQualificationManager(nil, extractor, model, "test", slog.New(slog.NewJSONHandler(&out, nil)),
		WithSubjectFirst(classifier, 100)), &out
}

func undecidedSubject(req qualification.ModelRequest) ([]qualification.ModelFinding, error) {
	return []qualification.ModelFinding{{
		Code: entities.QualificationSoftware, Verdict: entities.QualificationUnknown, LotID: req.LotID,
		Reason: "неясно", Origin: qualification.OriginSubjectFirst,
	}}, nil
}

func commonNoByTitle(req qualification.ModelRequest) []qualification.ModelFinding {
	return []qualification.ModelFinding{{
		Code: entities.QualificationSoftware, Verdict: entities.QualificationNo, LotID: req.LotID, Reason: "общее",
		Evidence: []qualification.ModelCitation{{ID: "e1", Quote: req.Evidence.Fragments[0].Text}},
	}}
}

func TestSubjectFirstDoesNotExcludeAmbiguousLots(t *testing.T) {
	for name, ids := range map[string][]string{
		"two bundled lots": {"1", "2"}, "five bundled lots": {"1", "2", "3", "4", "5"},
		"explicit license in bundled lot": {"1", "2"}, "missing lot ID": {""}, "repeated lot ID": {"1", "1"},
	} {
		t.Run(name, func(t *testing.T) {
			const title = "Возмещение транспортных расходов"
			input := subjectFirstInput("tektorg", "bundled")
			input.Card.Title, input.Card.Lots = title, nil
			for _, id := range ids {
				input.Card.Lots = append(
					input.Card.Lots,
					entities.ProcurementLot{ID: id, Subject: "Обновление КиберЩит"},
				)
			}
			if name == "explicit license in bundled lot" {
				input.Card.Lots[1].Subject = "Лицензия на программное обеспечение"
			}
			if name == "repeated lot ID" {
				input.Card.Lots[0].Subject = title
				input.Card.Properties = map[string]string{"Порядок подачи предложений": "По отдельным лотам"}
			}
			shortCalls := 0
			m, _ := subjectFirstFallbackManager(
				func(req qualification.ModelRequest) ([]qualification.ModelFinding, error) {
					shortCalls++
					finding := subjectFinding(req, entities.QualificationNo, title)
					finding[0].Evidence[0].ID = "e1"
					return finding, nil
				}, func(req qualification.ModelRequest) []qualification.ModelFinding {
					return []qualification.ModelFinding{{
						Code: entities.QualificationSoftware, Verdict: entities.QualificationNo, LotID: req.LotID,
						Evidence: []qualification.ModelCitation{{ID: "e1", Quote: req.Evidence.Fragments[0].Text}},
					}}
				}, "", false,
			)
			results, retry := m.qualify(t.Context(), input)
			require.False(t, retry)
			require.Zero(t, shortCalls)
			for _, result := range results {
				require.Equal(t, entities.QualificationUnknown, result.Conditions[0].Verdict)
				require.Equal(t, entities.QualificationUnverifiedFinding, result.Conditions[0].ReasonCode)
			}
		})
	}
}

func TestSubjectFirstFallbackRejectsGenericTitle(t *testing.T) {
	for _, title := range []string{
		"Оказание услуг", "Оказание услуг с предоставлением доступа", "Оказание комплекса услуг",
		"Проведение работ", "Организация работ", "Оказание полного комплекса услуг",
		"Оказание комплексных услуг", "Комплексное оказание услуг", "Оказание прочей услуги",
		"Оказание сопутствующей услуги", "Единая информационная система",
	} {
		t.Run(title, func(t *testing.T) {
			m, _ := subjectFirstFallbackManager(undecidedSubject, commonNoByTitle, "", false)
			input := subjectFirstInput("tektorg", "generic")
			input.Card.Title, input.Card.Lots = title, nil
			result, retry := m.qualifyUnit(t.Context(), input, nil)
			require.False(t, retry)
			require.Equal(t, entities.QualificationUnknown, result.Conditions[0].Verdict)
			require.Equal(t, entities.QualificationUnverifiedFinding, result.Conditions[0].ReasonCode)
		})
	}
}

func TestSubjectFirstUsesLotNameWhenItIsTheOnlyEvidence(t *testing.T) {
	input := lotSubjectInput("only-lot-name")
	input.Card.Title = ""
	var calls subjectFirstCalls
	m := subjectFirstManager(&calls, func(req qualification.ModelRequest) ([]qualification.ModelFinding, error) {
		require.Len(t, req.Evidence.Fragments, 1)
		fragment := req.Evidence.Fragments[0]
		require.Equal(t, req.LotID, fragment.LotID)
		finding := subjectFinding(req, entities.QualificationYes, input.Card.Lots[0].Subject)
		finding[0].Evidence[0].ID = fragment.ID
		return finding, nil
	})
	got, retry := m.qualifyUnit(t.Context(), input, nil)
	require.False(t, retry)
	require.Equal(t, entities.QualificationYes, got.Conditions[0].Verdict)
	require.Equal(t, []string{entities.QualificationSoftware}, calls.subject)
	require.Empty(t, calls.model)
}

func TestSubjectFirstFallbackKeepsVetoFromLotName(t *testing.T) {
	for _, name := range []string{"Поставка программного обеспечения", "Администрирование АИС"} {
		t.Run(name, func(t *testing.T) {
			input := lotSubjectInput("fallback-lot-name")
			input.Card.Lots[0].Subject = name
			m, _ := subjectFirstFallbackManager(undecidedSubject, commonNoByTitle, "", false)
			got, retry := m.qualifyUnit(t.Context(), input, nil)
			require.False(t, retry)
			require.Equal(t, entities.QualificationUnknown, got.Conditions[0].Verdict)
			require.Equal(t, entities.QualificationUnverifiedFinding, got.Conditions[0].ReasonCode)
		})
	}
}

func TestSubjectFirstRequiresEvidenceForNamedLot(t *testing.T) {
	const title = "Возмещение транспортных расходов"
	for _, flow := range []string{"short", "fallback", "budget"} {
		t.Run(flow, func(t *testing.T) {
			input := lotSubjectInput("named-lot")
			input.Card.Title, input.Card.Lots[0].Subject = title, "Сопровождение КиберЩит"
			answer := func(req qualification.ModelRequest) ([]qualification.ModelFinding, error) {
				if flow == "short" {
					finding := subjectFinding(req, entities.QualificationNo, title)
					finding[0].Evidence[0].ID = "e1"
					return finding, nil
				}
				return undecidedSubject(req)
			}
			m, _ := subjectFirstFallbackManager(answer, commonNoByTitle, "", false)
			ctx := t.Context()
			if flow == "budget" {
				bounded, cancel := context.WithTimeout(ctx, time.Minute)
				defer cancel()
				ctx = bounded
			}
			got, retry := m.qualifyUnit(ctx, input, nil)
			require.False(t, retry)
			require.Equal(t, entities.QualificationUnknown, got.Conditions[0].Verdict)
			require.Equal(t, entities.QualificationUnverifiedFinding, got.Conditions[0].ReasonCode)
		})
	}

	t.Run("specific document", func(t *testing.T) {
		input := lotSubjectInput("named-lot-with-specification")
		input.Card.Lots[0].Subject = "Обслуживание подъёмника"
		input.Documents = subjectFirstInputWithDocument("named-lot-with-specification").Documents
		const specification = "Предмет закупки: Техническое обслуживание подъёмника"
		m, _ := subjectFirstFallbackManager(
			undecidedSubject,
			func(req qualification.ModelRequest) []qualification.ModelFinding {
				for _, fragment := range req.Evidence.Fragments {
					if fragment.FileID != "" {
						return []qualification.ModelFinding{{
							Code: entities.QualificationSoftware, Verdict: entities.QualificationNo, LotID: req.LotID,
							Evidence: []qualification.ModelCitation{{ID: fragment.ID, Quote: specification}},
						}}
					}
				}
				return nil
			},
			specification,
			false,
		)
		got, retry := m.qualifyUnit(t.Context(), input, make(map[string]qualification.DocumentText))
		require.False(t, retry)
		require.Equal(t, entities.QualificationNo, got.Conditions[0].Verdict)
	})
}

func TestSubjectFirstProtectsTimeForUncachedDocuments(t *testing.T) {
	input := multiLotInput("next-document", 2)
	input.Documents = subjectFirstInputWithDocument("next-document").Documents
	input.Documents[0].File.LotID = "2"
	var lots []string
	m, _ := subjectFirstFallbackManager(
		func(req qualification.ModelRequest) ([]qualification.ModelFinding, error) {
			lots = append(lots, req.LotID)
			return undecidedSubject(req)
		}, commonNoByTitle, "Бумага офисная", false,
	)
	ctx, cancel := context.WithTimeout(t.Context(), 580*time.Second)
	defer cancel()
	results, retry := m.qualify(ctx, input)
	require.False(t, retry)
	require.Equal(t, []string{"2"}, lots)
	require.Len(t, results, 2)
	require.Equal(t, entities.QualificationNo, results[0].Conditions[0].Verdict)
}

func TestSubjectFirstStoresFallbackPathAndVersion(t *testing.T) {
	m, _ := subjectFirstFallbackManager(undecidedSubject, commonNoByTitle, "", false)
	m.subject = infoClassifier{}
	input := subjectFirstInput("tektorg", "persist-path")
	got, _ := m.qualifyUnit(t.Context(), input, nil)
	data, err := json.Marshal(got.Conditions[0])
	require.NoError(t, err)
	require.Contains(t, string(data), `"subjectPath":"subject-first-fallback"`)
	require.Contains(t, string(data), `"subjectVersion":"subject-v-1"`)
}

func TestSubjectFirstBudgetRequiresSlackForCommonAssessments(t *testing.T) {
	m := subjectFirstManager(&subjectFirstCalls{}, undecidedSubject)
	facts := qualificationCardFacts(subjectFirstInput("tektorg", "reserve"))
	commonCalls := 0
	for _, check := range facts.Conditions {
		if needsModel(check, facts) {
			commonCalls++
		}
	}
	require.Greater(t, commonCalls, 1)
	reserve := defaultCallTimeout + time.Duration(commonCalls)*qualification.DefaultAssessmentBudget
	require.False(t, m.subjectFits(reserve-time.Nanosecond, facts, 0, subjectLotScope{}))
	require.False(t, m.subjectFits(reserve, facts, 0, subjectLotScope{}))
	require.True(t, m.subjectFits(reserve+time.Nanosecond, facts, 0, subjectLotScope{}))
	require.False(t, m.subjectFits(reserve+time.Minute, facts, 0, subjectLotScope{unconverted: true}))
}

func TestSubjectFirstSkippedCommonPathHoldsNoForUnreadDocuments(t *testing.T) {
	for _, reason := range []string{"budget", "lots", "no_subject_text"} {
		t.Run(reason, func(t *testing.T) {
			input := subjectFirstInputWithDocument("common-incomplete")
			input.Card.Title = "Возмещение транспортных расходов"
			input.Card.Lots[0].Items = nil
			scope := subjectLotScope{}
			switch reason {
			case "lots":
				scope.limit = &lotsSkip{lots: 5}
			case "no_subject_text":
				input.Card.Title = ""
			}
			m, log := subjectFirstFallbackManager(
				undecidedSubject, commonNoByTitle, "Предмет закупки: Возмещение транспортных расходов", true,
			)
			m.subject = infoClassifier{}
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			got, retry := m.qualifyScoped(ctx, input, make(map[string]qualification.DocumentText), scope)
			require.False(t, retry)
			check := got.Conditions[0]
			require.Equal(t, entities.QualificationUnknown, check.Verdict)
			require.Equal(t, entities.QualificationIncompleteSource, check.ReasonCode)
			require.Equal(t, entities.QualificationSubjectCanaryCommon, check.Path)
			skips := logRecords(t, log, "qualification subject skipped")
			require.Len(t, skips, 1)
			require.Equal(t, reason, skips[0]["reason"])

			m.subjectPercent = 0
			control, retry := m.qualifyScoped(ctx, input, make(map[string]qualification.DocumentText), scope)
			require.False(t, retry)
			require.Equal(t, entities.QualificationNo, control.Conditions[0].Verdict)
			require.Empty(t, control.Conditions[0].Path)
		})
	}
}

func TestSubjectFirstFallbackNoDoesNotExcludeWithUnreadDocuments(t *testing.T) {
	for name, tc := range map[string]struct {
		text    string
		limited bool
		state   entities.QualificationState
	}{
		"unread specification":   {"", true, entities.QualificationAdmitted},
		"readable specification": {"Бумага, 500 листов", false, entities.QualificationExcluded},
	} {
		t.Run(name, func(t *testing.T) {
			m, _ := subjectFirstFallbackManager(undecidedSubject, commonNoByTitle, tc.text, tc.limited)
			input := subjectFirstInputWithDocument("61")
			input.Card.Title = "Возмещение транспортных расходов"
			got, retry := m.qualifyUnit(
				t.Context(),
				input,
				make(map[string]qualification.DocumentText),
			)
			require.False(t, retry)
			require.Equal(t, tc.state, got.State)
			require.Contains(t, got.Conditions[0].Note, "перепроверен по документам", "fallback marker on every exit")
			if tc.state == entities.QualificationAdmitted {
				require.Equal(t, entities.QualificationUnknown, got.Conditions[0].Verdict)
				require.Equal(t, entities.QualificationIncompleteSource, got.Conditions[0].ReasonCode)
			}
		})
	}
}

func TestSubjectFirstFallbackKeepsMarkersWhenCommonStaysSilent(t *testing.T) {
	m, _ := subjectFirstFallbackManager(
		undecidedSubject,
		func(qualification.ModelRequest) []qualification.ModelFinding {
			return nil
		},
		"Бумага",
		false,
	)
	got, _ := m.qualifyUnit(
		t.Context(),
		subjectFirstInputWithDocument("62"),
		make(map[string]qualification.DocumentText),
	)
	require.Equal(t, entities.QualificationUnknown, got.Conditions[0].Verdict)
	require.Contains(t, got.Conditions[0].Note, "Предмет проверен моделью по названию и позициям")
	require.Contains(t, got.Conditions[0].Note, "перепроверен по документам")
}

func TestSubjectFirstFallbackLogCarriesKeyGroupAndPath(t *testing.T) {
	m, out := subjectFirstFallbackManager(
		undecidedSubject,
		func(qualification.ModelRequest) []qualification.ModelFinding {
			return nil
		},
		"Бумага",
		false,
	)
	input := subjectFirstInputWithDocument("63")
	m.qualifyUnit(t.Context(), input, make(map[string]qualification.DocumentText))
	subject := logRecords(t, out, "qualification subject usage")
	require.Len(t, subject, 1)
	require.Equal(t, "subject-first", subject[0]["path"])
	var common []map[string]any
	for _, record := range logRecords(t, out, "qualification model usage") {
		if record["path"] == "subject-first-fallback" {
			common = append(common, record)
		}
	}
	require.Len(t, common, 1, "only the subject recheck carries the fallback path")
	require.Equal(t, "tektorg:63", common[0]["key"])
	require.Equal(t, "1", common[0]["lot"])
	require.EqualValues(t, qualification.CanaryGroup(input.Key), common[0]["group"])
	require.EqualValues(t, 100, common[0]["percent"])
}
func TestSubjectFirstLogCarriesGroupSettingsAndEstimatedCost(t *testing.T) {
	var out bytes.Buffer
	classifier := infoClassifier{}
	m := NewQualificationManager(nil, nil, qualificationModelFunc(func(
		context.Context, qualification.ModelRequest,
	) ([]qualification.ModelFinding, qualification.ModelUsage, error) {

		return nil, qualification.ModelUsage{}, nil
	}), "test", slog.New(slog.NewJSONHandler(&out, nil)), WithSubjectFirst(classifier, 40))
	key := entities.ProcurementKey{Source: "tektorg", ExternalID: "1"}
	for i := range 100 {
		key.ExternalID = strconv.Itoa(i)
		if qualification.InCanary(key, 40) {
			break
		}
	}
	m.qualifyUnit(t.Context(), subjectFirstInput(key.Source, key.ExternalID), nil)
	var found map[string]any
	for _, line := range bytes.Split(bytes.TrimSpace(out.Bytes()), []byte("\n")) {
		var record map[string]any
		require.NoError(t, json.Unmarshal(line, &record))
		if record["msg"] == "qualification subject usage" {
			found = record
		}
	}
	require.NotNil(t, found)
	require.Equal(t, key.Source+":"+key.ExternalID, found["key"])
	require.EqualValues(t, qualification.CanaryGroup(key), found["group"])
	require.EqualValues(t, 40, found["percent"])
	require.Equal(t, "test-model", found["subject_model"])
	require.Equal(t, "low", found["subject_reasoning"])
	require.EqualValues(t, 2800, found["subject_max_tokens"])
	require.Equal(t, "subject-v-1", found["subject_version"])
	require.Equal(t, true, found["cost_estimated"])
	require.InDelta(t, 0.0012, found["cost_estimate"], 1e-9)
	require.Equal(t, "subject-first", found["path"])
}

type infoClassifier struct{ timeout time.Duration }

func (c infoClassifier) Info() qualification.SubjectInfo {
	return qualification.SubjectInfo{
		Model: "test-model", Reasoning: "low", MaxTokens: 2800, Version: "subject-v-1", CallTimeout: c.timeout,
	}
}

func (infoClassifier) Classify(
	context.Context, qualification.ModelRequest,
) ([]qualification.ModelFinding, qualification.ModelUsage, error) {

	estimate := 0.0012
	return nil, qualification.ModelUsage{Model: "test-model", CostEstimate: &estimate}, nil
}

func TestSubjectFirstCardShapesWithLotsAndDocuments(t *testing.T) {
	paper := func(req qualification.ModelRequest) ([]qualification.ModelFinding, error) {
		return subjectFinding(req, entities.QualificationNo, "Бумага офисная А4"), nil
	}
	build := func(id string) entities.QualificationInput {
		input := subjectFirstInputWithDocument(id)
		input.Card.Title = "Оказание услуг"
		input.Card.Lots[0].Subject = "Поставка бумаги"
		input.Card.Lots[0].Items = []entities.ProcurementItem{{Name: "Бумага офисная А4"}}
		return input
	}
	for name, tc := range map[string]struct {
		text    string
		limited bool
		state   entities.QualificationState
		verdict entities.QualificationVerdict
	}{
		"readable specification without software": {"Бумага, 500 листов", false,
			entities.QualificationExcluded, entities.QualificationNo},
		"specification names a license": {"Предмет закупки: Лицензия Kaspersky Endpoint Security", false,
			entities.QualificationAdmitted, entities.QualificationYes},
		"unread specification": {"", true, entities.QualificationAdmitted, entities.QualificationUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			var calls subjectFirstCalls
			m := subjectFirstWithDocument(&calls, paper, tc.text, tc.limited)
			got, _ := m.qualifyUnit(t.Context(), build("50"), make(map[string]qualification.DocumentText))
			require.Equal(t, tc.state, got.State)
			require.Equal(t, tc.verdict, got.Conditions[0].Verdict)
		})
	}

	t.Run("several lots, only one has an unread specification", func(t *testing.T) {
		input := multiLotInput("51", 2)
		input.Documents = []entities.QualificationDocument{{
			File: entities.ProcurementFile{ID: "tz2", Name: "tz2.docx", LotID: "2"}, State: qualificationDocumentReady,
			Object: &entities.ProcurementObject{SHA256: "tz2"},
		}}
		var calls subjectFirstCalls
		m := subjectFirstWithDocument(
			&calls,
			func(req qualification.ModelRequest) ([]qualification.ModelFinding, error) {
				lot := req.LotID
				return subjectFinding(req, entities.QualificationNo, "Бумага офисная номер "+lot), nil
			},
			"",
			true,
		)
		results, _ := m.qualify(t.Context(), input)
		require.Len(t, results, 2)
		require.Equal(t, entities.QualificationExcluded, results[0].State, "lot 1 has no documents of its own")
		require.Equal(t, entities.QualificationAdmitted, results[1].State)
		require.Equal(t, entities.QualificationIncompleteSource, results[1].Conditions[0].ReasonCode)
	})
}

func TestSubjectFirstSkippedLotsLogOnlyAfterEarlyExitsAndWithTheCanary(t *testing.T) {
	var out bytes.Buffer
	var calls subjectFirstCalls
	m := subjectFirstManager(&calls, func(_ qualification.ModelRequest) ([]qualification.ModelFinding, error) {
		return nil, nil
	})
	m.log = slog.New(slog.NewJSONHandler(&out, nil))
	closed := multiLotInput("70", subjectFirstMaxLots+1)
	closed.Card.Status = entities.ProcurementStatusClosed
	m.qualify(t.Context(), closed)
	require.Empty(t, logRecords(t, &out, "qualification subject skipped"), "a closed procurement exits early")

	out.Reset()
	plain := NewQualificationManager(nil, nil, qualificationModelFunc(func(
		context.Context, qualification.ModelRequest,
	) ([]qualification.ModelFinding, qualification.ModelUsage, error) {

		return nil, qualification.ModelUsage{}, nil
	}), "test", slog.New(slog.NewJSONHandler(&out, nil)))
	plain.qualify(t.Context(), multiLotInput("71", subjectFirstMaxLots+1))
	require.Empty(t, logRecords(t, &out, "qualification subject skipped"), "no classifier, no canary")

	out.Reset()
	m.log = slog.New(slog.NewJSONHandler(&out, nil))
	m.qualify(t.Context(), multiLotInput("72", subjectFirstMaxLots+1))
	require.Len(t, logRecords(t, &out, "qualification subject skipped"), 1)
}

func TestSubjectFirstLotWithoutTextIsLogged(t *testing.T) {
	var out bytes.Buffer
	input := subjectFirstInput("tektorg", "73")
	input.Card.Title = ""
	input.Card.Lots[0].Items = []entities.ProcurementItem{{Name: " "}}
	input.Card.Properties = map[string]string{"Способ закупки": "Запрос предложений"}
	var calls subjectFirstCalls
	m := subjectFirstManager(&calls, func(_ qualification.ModelRequest) ([]qualification.ModelFinding, error) {
		return nil, nil
	})
	m.log = slog.New(slog.NewJSONHandler(&out, nil))
	m.qualifyUnit(t.Context(), input, nil)
	skipped := logRecords(t, &out, "qualification subject skipped")
	require.Len(t, skipped, 1)
	require.Equal(t, "no_subject_text", skipped[0]["reason"])
	require.Equal(t, "tektorg:73", skipped[0]["key"])
	require.Equal(t, "1", skipped[0]["lot"])
	require.Equal(t, "canary-common", skipped[0]["path"])
}

func TestSubjectFirstBudgetFollowsTheConfiguredTimeouts(t *testing.T) {
	// The short call costs 120 s. Common subject, submission and SMB each cost up to 150 s.
	for name, tc := range map[string]struct {
		left        time.Duration
		wantSubject int
	}{
		"too little for all criteria": {500 * time.Second, 0},
		"fits all criteria":           {580 * time.Second, 1},
	} {
		t.Run(name, func(t *testing.T) {
			var calls subjectFirstCalls
			model := qualificationModelFunc(func(
				_ context.Context, req qualification.ModelRequest,
			) ([]qualification.ModelFinding, qualification.ModelUsage, error) {

				calls.model = append(calls.model, req.Criteria[0])
				return nil, qualification.ModelUsage{}, nil
			})
			subject := subjectClassifierFunc(func(
				_ context.Context, req qualification.ModelRequest,
			) ([]qualification.ModelFinding, qualification.ModelUsage, error) {

				calls.subject = append(calls.subject, req.Criteria[0])
				return nil, qualification.ModelUsage{}, nil
			})
			m := NewQualificationManager(
				nil,
				nil,
				model,
				"test",
				slog.New(slog.DiscardHandler),
				WithSubjectFirst(
					timedClassifier{subject, 120 * time.Second},
					100,
				),
				WithCommonCallBudget(150*time.Second),
			)
			ctx, cancel := context.WithTimeout(t.Context(), tc.left)
			defer cancel()
			input := subjectFirstInput("tektorg", "80")
			price := "10000"
			input.Card.InitialPrice = &price
			input.Card.Currency = "RUB"
			m.qualifyUnit(ctx, input, nil)
			require.Len(t, calls.subject, tc.wantSubject)
		})
	}
}

type timedClassifier struct {
	subjectClassifierFunc

	timeout time.Duration
}

func (c timedClassifier) Info() qualification.SubjectInfo {
	return qualification.SubjectInfo{CallTimeout: c.timeout}
}

func TestModelUsageLogsCarryTheCohortOfEveryProcurement(t *testing.T) {
	var inside, outside entities.ProcurementKey
	for i := range 100 {
		key := entities.ProcurementKey{Source: "tektorg", ExternalID: strconv.Itoa(i)}
		if qualification.InCanary(key, 50) && inside.Source == "" {
			inside = key
		}
		if !qualification.InCanary(key, 50) && outside.Source == "" {
			outside = key
		}
	}
	for key, wantPath := range map[entities.ProcurementKey]string{inside: "canary-common", outside: "control"} {
		var out bytes.Buffer
		model := qualificationModelFunc(func(
			context.Context, qualification.ModelRequest,
		) ([]qualification.ModelFinding, qualification.ModelUsage, error) {

			return nil, qualification.ModelUsage{}, nil
		})
		subject := subjectClassifierFunc(func(
			_ context.Context, req qualification.ModelRequest,
		) ([]qualification.ModelFinding, qualification.ModelUsage, error) {

			return undecidedFindings(req), qualification.ModelUsage{}, nil
		})
		m := NewQualificationManager(nil, nil, model, "test", slog.New(slog.NewJSONHandler(&out, nil)),
			WithSubjectFirst(subject, 50))
		m.qualifyUnit(t.Context(), subjectFirstInput(key.Source, key.ExternalID), nil)
		records := logRecords(t, &out, "qualification model usage")
		require.NotEmpty(t, records)
		for _, record := range records {
			require.Equal(t, key.Source+":"+key.ExternalID, record["key"])
			require.EqualValues(t, qualification.CanaryGroup(key), record["group"])
			require.EqualValues(t, 50, record["percent"])
			require.NotEmpty(t, record["criterion"])
			if record["path"] == "subject-first-fallback" {
				continue
			}
			require.Equal(t, wantPath, record["path"])
		}
	}
}

func undecidedFindings(req qualification.ModelRequest) []qualification.ModelFinding {
	findings, _ := undecidedSubject(req)
	return findings
}

func TestSubjectFirstLotsLogComesFromTheFirstLotThatReachesTheCheck(t *testing.T) {
	var out bytes.Buffer
	var calls subjectFirstCalls
	m := subjectFirstManager(&calls, func(_ qualification.ModelRequest) ([]qualification.ModelFinding, error) {
		return nil, nil
	})
	m.log = slog.New(slog.NewJSONHandler(&out, nil))
	input := multiLotInput("81", subjectFirstMaxLots+1)
	input.Card.Lots[0].Subject = "Ремонт кровли здания" // the rules settle lot 0 before any model call
	m.qualify(t.Context(), input)
	skipped := logRecords(t, &out, "qualification subject skipped")
	require.Len(t, skipped, 1)
	require.Equal(t, "lots", skipped[0]["reason"])
	require.EqualValues(t, subjectFirstMaxLots+1, skipped[0]["lots"])
}

func TestSubjectFirstEvidenceOfTheLotNameDoesNotTouchOtherCriteria(t *testing.T) {
	build := func(subject string) entities.QualificationInput {
		input := lotSubjectInput("82")
		input.Card.Lots[0].Subject = subject
		return input
	}
	// A lot name that looks like a price, a submission rule or an SMB rule must not move those criteria.
	hostile := "НМЦ: 500000 руб."
	run := func(subject string) []entities.QualificationCheck {
		var calls subjectFirstCalls
		m := subjectFirstManager(&calls, func(req qualification.ModelRequest) ([]qualification.ModelFinding, error) {
			return undecidedFindings(req), nil
		})
		got, _ := m.qualifyUnit(t.Context(), build(subject), nil)
		return got.Conditions[1:]
	}
	require.Equal(t, run("Поставка бумаги"), run(hostile))
}
