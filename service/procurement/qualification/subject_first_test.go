package qualification

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"git.limits.run/ksg/ai_forge/backend/entities"
	proxyv1 "git.limits.run/ksg/ai_forge/backend/gen/proxy/v1"
)

func subjectCard() entities.QualificationInput {
	return entities.QualificationInput{
		CardVersion: "card-v1",
		Card: entities.ProcurementCard{
			ProcurementSummary: entities.ProcurementSummary{Title: "Продление лицензий «Альфа-Учёт» & <Бета>"},
			Properties: map[string]string{
				"Описание": "Лицензии на 2027 год\nВторая строка", "Прочее": "не входит",
			},
			Lots: []entities.ProcurementLot{{ID: "1", Items: []entities.ProcurementItem{
				{Name: "Лицензия Альфа-Учёт", Description: "Право использования на 12 месяцев"},
				{Name: "Сертификат поддержки"},
			}}},
		},
	}
}

func subjectEvidence() EvidenceSet {
	set := BuildEvidence(subjectCard(), []DocumentText{{
		File: entities.QualificationDocument{File: entities.ProcurementFile{ID: "d", Name: "doc.txt"},
			Object: &entities.ProcurementObject{SHA256: "x"}},
		Text: "Документ с лицензией не должен попасть в текст",
	}})
	return set
}

func newTestSubjectClassifier(
	t *testing.T, handler func(context.Context, *proxyv1.ChatRequest) (*proxyv1.ChatResponse, error),
) *SubjectClassifier {

	t.Helper()
	classifier, err := NewSubjectClassifier(testChatClient(t, handler), testKey, SubjectSettings{
		Provider: ProviderOpenRouter, Model: testModel, Reasoning: "high", MaxTokens: 8192,
	})
	require.NoError(t, err)
	return classifier
}

func subjectReply(content string) func(context.Context, *proxyv1.ChatRequest) (*proxyv1.ChatResponse, error) {
	return func(context.Context, *proxyv1.ChatRequest) (*proxyv1.ChatResponse, error) {
		response := validChatResponse()
		response.Content = content
		return response, nil
	}
}

func TestSubjectTextParity(t *testing.T) {
	text, fragments := subjectText(subjectEvidence(), "")
	// The lot has ID "1": fragments with a lot ID apply only to that lot.
	require.Equal(t, "название: Продление лицензий «Альфа-Учёт» & <Бета>\nописание: Лицензии на 2027 год\n"+
		"описание: Вторая строка", text)
	require.Len(t, fragments, 2)

	text, fragments = subjectText(subjectEvidence(), "1")
	require.Equal(t, "название: Продление лицензий «Альфа-Учёт» & <Бета>\n"+
		"описание: Лицензии на 2027 год\nописание: Вторая строка\n"+
		"позиция: Лицензия Альфа-Учёт\nописание: Право использования на 12 месяцев\n"+
		"позиция: Сертификат поддержки", text)
	for _, fragment := range fragments {
		require.False(t, fragment.document)
	}

	user, err := subjectUserMessage("lot-1", text)
	require.NoError(t, err)
	// Compact separators, Cyrillic as is, no HTML escaping.
	//nolint:testifylint // byte-for-byte parity, not JSON equivalence
	require.Equal(t, `{"id":"lot-1","text":"название: Продление лицензий «Альфа-Учёт» & <Бета>\n`+
		`описание: Лицензии на 2027 год\nописание: Вторая строка\n`+
		`позиция: Лицензия Альфа-Учёт\nописание: Право использования на 12 месяцев\n`+
		`позиция: Сертификат поддержки"}`, user)
}

func TestSubjectTextTruncatesByRunes(t *testing.T) {
	set := EvidenceSet{Fragments: []EvidenceFragment{
		{ID: "e1", Source: cardTitleSource, Text: strings.Repeat("я", subjectTextRunes+500)},
	}}
	text, _ := subjectText(set, "")
	body := strings.TrimSuffix(text, subjectTruncatedMark)
	require.Len(t, []rune(body), subjectTextRunes)
	require.True(t, strings.HasSuffix(text, subjectTruncatedMark))
	require.True(t, utf8.ValidString(text))

	short, _ := subjectText(EvidenceSet{Fragments: []EvidenceFragment{
		{ID: "e1", Source: cardTitleSource, Text: strings.Repeat("я", 100)},
	}}, "")
	require.NotContains(t, short, "обрезано")
}

func TestInCanaryIsDeterministic(t *testing.T) {
	key := entities.ProcurementKey{Source: "b2bcenter", ExternalID: "4676226"}
	require.False(t, InCanary(key, 0))
	require.True(t, InCanary(key, 100))
	// fnv32a("b2bcenter:4676226") % 100 == 45 (standard FNV-1a, computed independently).
	require.False(t, InCanary(key, 45))
	require.True(t, InCanary(key, 46))
	first := InCanary(key, 50)
	for range 5 {
		require.Equal(t, first, InCanary(key, 50))
	}
	hits := 0
	for i := range 1000 {
		if InCanary(entities.ProcurementKey{Source: "tektorg", ExternalID: strconv.Itoa(i)}, 20) {
			hits++
		}
	}
	require.InDelta(t, 200, hits, 60)
	for percent := 1; percent < 100; percent++ {
		if InCanary(key, percent) {
			require.True(t, InCanary(key, percent+1))
		}
	}
}

func TestSubjectClassifierRequest(t *testing.T) {
	var got *proxyv1.ChatRequest
	classifier := newTestSubjectClassifier(
		t,
		func(_ context.Context, r *proxyv1.ChatRequest) (*proxyv1.ChatResponse, error) {
			got = r
			return subjectReply(
				`{"software_subject":"yes","mixed":false,"reason":"лицензии","evidence":"Лицензия Альфа-Учёт"}`,
			)(
				nil,
				r,
			)
		},
	)
	findings, _, err := classifier.Classify(t.Context(), ModelRequest{
		Evidence: subjectEvidence(), Criteria: []string{entities.QualificationSoftware}, LotID: "1",
	})
	require.NoError(t, err)
	require.Len(t, findings, 1)
	require.Equal(t, strings.TrimSpace(subjectPrompt), got.GetMessages()[0].GetContent())
	require.NotEmpty(t, got.GetMessages()[0].GetContent())
	require.Equal(t, proxyv1.ReasoningEffort_REASONING_EFFORT_HIGH, got.GetReasoningEffort())
	require.EqualValues(t, 8192, got.GetMaxTokens())
	require.Equal(t, subjectSchema, got.GetResponseFormat().GetSchema()) //nolint:testifylint // byte equality
	require.Equal(t, classifier.session, got.GetSessionId())
	require.Contains(t, got.GetMessages()[1].GetContent(), `{"id":"1","text":"название:`)
	require.NotContains(t, got.GetMessages()[1].GetContent(), "Документ с лицензией")

	// Another configuration yields another session; the same one the same session.
	other, err := NewSubjectClassifier(testChatClient(t, subjectReply("")), testKey, SubjectSettings{
		Provider: ProviderOpenRouter, Model: testModel, Reasoning: "low", MaxTokens: 2800,
	})
	require.NoError(t, err)
	require.NotEqual(t, classifier.session, other.session)
	same, err := NewSubjectClassifier(testChatClient(t, subjectReply("")), testKey, SubjectSettings{
		Provider: ProviderOpenRouter, Model: testModel, Reasoning: "high", MaxTokens: 8192,
	})
	require.NoError(t, err)
	require.Equal(t, classifier.session, same.session)
}

func applySubject(t *testing.T, content string) entities.QualificationCheck {
	t.Helper()
	input := subjectCard()
	evidence := BuildEvidence(input, nil)
	classifier := newTestSubjectClassifier(t, subjectReply(content))
	facts := CheckCard(input.Card, entities.QualificationInput{}.LeaseUntil)
	facts.LotID = "1"
	facts.Conditions[softwareIndex] = entities.QualificationCheck{
		Code: entities.QualificationSoftware, Verdict: entities.QualificationUnknown,
		ReasonCode: entities.QualificationMissingEvidence,
	}
	findings, _, err := classifier.Classify(t.Context(), ModelRequest{
		Evidence: evidence, Criteria: []string{entities.QualificationSoftware}, LotID: "1",
	})
	require.NoError(t, err)
	return ApplyFindings(facts, evidence, findings).Conditions[softwareIndex]
}

func TestSubjectFirstVerdicts(t *testing.T) {
	yes := applySubject(
		t,
		`{"software_subject":"yes","mixed":false,"reason":"лицензии","evidence":"Лицензия Альфа-Учёт"}`,
	)
	require.Equal(t, entities.QualificationYes, yes.Verdict)
	require.Equal(t, subjectFirstYesNote, yes.Note)
	require.Len(t, yes.Evidence, 1)

	// Position quote is verbatim in the title ("Продление лицензий ...") and passes without
	// the softwareSubject regexps.
	no := applySubject(t, `{"software_subject":"no","mixed":false,"reason":"ремонт","evidence":"Сертификат поддержки"}`)
	require.Equal(t, entities.QualificationUnknown, no.Verdict, "software clues in the card veto the exclusion")
	require.Equal(t, entities.QualificationUnverifiedFinding, no.ReasonCode)

	for name, content := range map[string]string{
		"unknown":         `{"software_subject":"unknown","mixed":false,"reason":"неясно","evidence":""}`,
		"mixed yes":       `{"software_subject":"yes","mixed":true,"reason":"смесь","evidence":"Лицензия Альфа-Учёт"}`,
		"mixed no":        `{"software_subject":"no","mixed":true,"reason":"смесь","evidence":"Лицензия Альфа-Учёт"}`,
		"yes not in text": `{"software_subject":"yes","mixed":false,"reason":"лицензии","evidence":"Лицензия Омега-Плюс"}`,
		"yes empty quote": `{"software_subject":"yes","mixed":false,"reason":"лицензии","evidence":""}`,
		"no not in text":  `{"software_subject":"no","mixed":false,"reason":"товары","evidence":"Поставка канцтоваров"}`,
	} {
		t.Run(name, func(t *testing.T) {
			check := applySubject(t, content)
			require.Equal(t, entities.QualificationUnknown, check.Verdict)
		})
	}
	require.Equal(
		t,
		entities.QualificationUnverifiedFinding,
		applySubject(
			t,
			`{"software_subject":"no","mixed":false,"reason":"товары","evidence":"Поставка канцтоваров"}`,
		).ReasonCode,
	)
}

func TestSubjectFirstNoWithVerbatimQuoteExcludes(t *testing.T) {
	input := entities.QualificationInput{CardVersion: "v", Card: entities.ProcurementCard{
		ProcurementSummary: entities.ProcurementSummary{Title: "Ремонт кровли здания администрации"},
		Lots: []entities.ProcurementLot{
			{ID: "1", Items: []entities.ProcurementItem{{Name: "Кровельные работы"}}},
		},
	}}
	evidence := BuildEvidence(input, nil)
	classifier := newTestSubjectClassifier(t, subjectReply(
		`{"software_subject":"no","mixed":false,"reason":"ремонт","evidence":"Кровельные работы"}`))
	facts := entities.QualificationFacts{LotID: "1"}
	facts.Conditions[softwareIndex] = entities.QualificationCheck{
		Code: entities.QualificationSoftware, Verdict: entities.QualificationUnknown,
		ReasonCode: entities.QualificationMissingEvidence,
	}
	findings, _, err := classifier.Classify(t.Context(), ModelRequest{
		Evidence: evidence, Criteria: []string{entities.QualificationSoftware}, LotID: "1",
	})
	require.NoError(t, err)
	check := ApplyFindings(facts, evidence, findings).Conditions[softwareIndex]
	require.Equal(t, entities.QualificationNo, check.Verdict)
	require.Equal(t, subjectFirstNoNote, check.Note)
}

func TestSubjectFirstDoesNotRelaxOtherCriteria(t *testing.T) {
	evidence := EvidenceSet{
		Fragments: []EvidenceFragment{{ID: "e1", Source: "card.x", Text: "Участие открыто для всех поставщиков"}},
	}
	facts := entities.QualificationFacts{}
	facts.Conditions[smbIndex] = entities.QualificationCheck{
		Code:    entities.QualificationSMB,
		Verdict: entities.QualificationUnknown,
	}
	finding := ModelFinding{
		Code:    entities.QualificationSMB,
		Verdict: entities.QualificationYes,
		Evidence: []ModelCitation{
			{ID: "e1", Quote: "Участие открыто для всех поставщиков"},
		},
		Origin: OriginSubjectFirst,
	}
	require.Equal(
		t,
		entities.QualificationYes,
		ApplyFindings(facts, evidence, []ModelFinding{finding}).Conditions[smbIndex].Verdict,
	)
	finding.Origin = ""
	require.Equal(
		t,
		entities.QualificationYes,
		ApplyFindings(facts, evidence, []ModelFinding{finding}).Conditions[smbIndex].Verdict,
	)
	require.Empty(t, findingNote(nmcIndex, ModelFinding{Origin: OriginSubjectFirst}, nil))
}

func TestSubjectClassifierErrors(t *testing.T) {
	request := ModelRequest{Evidence: subjectEvidence(), Criteria: []string{entities.QualificationSoftware}, LotID: "1"}
	for name, handler := range map[string]func(context.Context, *proxyv1.ChatRequest) (*proxyv1.ChatResponse, error){
		"rpc error": func(context.Context, *proxyv1.ChatRequest) (*proxyv1.ChatResponse, error) {
			return nil, status.Error(codes.Unavailable, "down")
		},
		"bad json":      subjectReply(`{"software_subject":"maybe"`),
		"bad verdict":   subjectReply(`{"software_subject":"maybe","mixed":false,"reason":"x","evidence":""}`),
		"empty reason":  subjectReply(`{"software_subject":"yes","mixed":false,"reason":" ","evidence":"Лицензия"}`),
		"unknown field": subjectReply(`{"software_subject":"yes","mixed":false,"reason":"x","evidence":"","extra":1}`),
		"wrong model": func(context.Context, *proxyv1.ChatRequest) (*proxyv1.ChatResponse, error) {
			response := validChatResponse()
			response.Model, response.Content = "other/model", `{}`
			return response, nil
		},
		"truncated": func(context.Context, *proxyv1.ChatRequest) (*proxyv1.ChatResponse, error) {
			response := validChatResponse()
			response.FinishReason, response.Content = proxyv1.FinishReason_FINISH_REASON_LENGTH, "{}"
			return response, nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := newTestSubjectClassifier(t, handler).Classify(t.Context(), request)
			require.Error(t, err)
		})
	}
	classifier := newTestSubjectClassifier(t, subjectReply(""))
	_, _, err := classifier.Classify(t.Context(), ModelRequest{Criteria: []string{entities.QualificationNMC}})
	require.Error(t, err)
}

func TestNewSubjectClassifierValidates(t *testing.T) {
	client := testChatClient(t, subjectReply(""))
	for _, settings := range []SubjectSettings{
		{Reasoning: "low", MaxTokens: 1},
		{Provider: ProviderOpenRouter, Model: testModel, Reasoning: "low"},
		{Provider: ProviderOpenRouter, Model: testModel, Reasoning: "extreme", MaxTokens: 1},
		{Provider: ProviderOpenRouter, Model: testModel, Reasoning: "low", MaxTokens: 1, CallTimeout: -1},
	} {
		_, err := NewSubjectClassifier(client, testKey, settings)
		require.Error(t, err)
	}
	_, err := NewSubjectClassifier(
		client,
		" ",
		SubjectSettings{Provider: ProviderOpenRouter, Model: testModel, Reasoning: "low", MaxTokens: 1},
	)
	require.Error(t, err)
}

func TestSubjectFirstDoesNotChangePipelineVersion(t *testing.T) {
	settings := testNeuralSettings()
	before, err := PipelineVersion(settings)
	require.NoError(t, err)
	proxy, err := NewNeuralProxy(testChatClient(t, subjectReply("")), testKey, settings)
	require.NoError(t, err)
	_, err = NewSubjectClassifier(testChatClient(t, subjectReply("")), testKey,
		SubjectSettings{Provider: ProviderOpenRouter, Model: testModel, Reasoning: "high", MaxTokens: 8192})
	require.NoError(t, err)
	require.Equal(t, before, proxy.Version())
	require.NotContains(t, subjectPrompt, "rules-v8")
}

func TestSubjectFirstOriginOnlyForSoftwareSubject(t *testing.T) {
	require.True(t, ModelFinding{Code: entities.QualificationSoftware, Origin: OriginSubjectFirst}.subjectFirst())
	require.False(t, ModelFinding{Code: entities.QualificationSMB, Origin: OriginSubjectFirst}.subjectFirst())
	require.False(t, ModelFinding{Code: entities.QualificationSoftware}.subjectFirst())
}

func TestClassifyRefusesLotWithoutSubjectText(t *testing.T) {
	classifier := newTestSubjectClassifier(t, subjectReply("{}"))
	empty := EvidenceSet{Fragments: []EvidenceFragment{{ID: "e1", Source: "card.kind", Text: "Закупка"}}}
	require.False(t, HasSubjectText(empty, ""))
	_, _, err := classifier.Classify(t.Context(), ModelRequest{
		Evidence: empty, Criteria: []string{entities.QualificationSoftware},
	})
	require.ErrorIs(t, err, ErrNoSubjectText)
	require.True(t, HasSubjectText(subjectEvidence(), "1"))
}

func noFinding(fragmentID, quote, lotID string) []ModelFinding {
	return []ModelFinding{{
		Code: entities.QualificationSoftware, Verdict: entities.QualificationNo, LotID: lotID, Reason: "тест",
		Evidence: []ModelCitation{{ID: fragmentID, Quote: quote}}, Origin: OriginSubjectFirst,
	}}
}

func unknownSoftware(lotID string) entities.QualificationFacts {
	facts := entities.QualificationFacts{LotID: lotID, EvidenceComplete: true}
	facts.Conditions[softwareIndex] = entities.QualificationCheck{
		Code: entities.QualificationSoftware, Verdict: entities.QualificationUnknown,
		ReasonCode: entities.QualificationMissingEvidence,
	}
	return facts
}

func TestSubjectFirstNoQuoteMustBeSignificantNameLine(t *testing.T) {
	set := EvidenceSet{Complete: true, Fragments: []EvidenceFragment{
		{ID: "e1", Source: cardTitleSource, Text: "Поставка канцелярских товаров для офиса"},
		{ID: "e2", Source: "card.lots.items", LotID: "1", Text: "Бумага офисная А4\nСрок поставки по заявке заказчика"},
		{ID: "e3", Source: "card.Описание", Text: "Срок поставки по заявке заказчика"},
		{ID: "e4", Source: "card.lots.items", LotID: "2", Text: "Степлеры металлические"},
		{ID: "e5", Source: "Документ.docx", LotID: "1", document: true, Text: "Предмет закупки: Бумага офисная А4"},
	}}
	for name, tc := range map[string]struct {
		id, quote string
		want      entities.QualificationVerdict
	}{
		"whole title":              {"e1", "Поставка канцелярских товаров для офиса", entities.QualificationNo},
		"most of the title":        {"e1", "Поставка канцелярских товаров", entities.QualificationNo},
		"short part of the title":  {"e1", "для офиса", entities.QualificationUnknown},
		"position name":            {"e2", "Бумага офисная А4", entities.QualificationNo},
		"service line of position": {"e2", "Срок поставки по заявке заказчика", entities.QualificationUnknown},
		"general description":      {"e3", "Срок поставки по заявке заказчика", entities.QualificationUnknown},
		"other lot":                {"e4", "Степлеры металлические", entities.QualificationUnknown},
		"document":                 {"e5", "Предмет закупки: Бумага офисная А4", entities.QualificationUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			facts := ApplyFindings(unknownSoftware("1"), set, noFinding(tc.id, tc.quote, "1"))
			require.Equal(t, tc.want, facts.Conditions[softwareIndex].Verdict)
			if tc.want == entities.QualificationUnknown {
				require.Contains(t, facts.Conditions[softwareIndex].Note, subjectFirstCohortNote)
			}
		})
	}
}

func TestSubjectFirstNoNeedsLotInMultiLotCard(t *testing.T) {
	set := EvidenceSet{Complete: true, Fragments: []EvidenceFragment{
		{ID: "e1", Source: cardTitleSource, Text: "Поставка канцелярских товаров"},
		{ID: "e2", Source: "card.lots.items", LotID: "1", Text: "Бумага офисная А4"},
		{ID: "e3", Source: "card.lots.items", LotID: "2", Text: "Степлеры металлические"},
	}}
	facts := ApplyFindings(unknownSoftware(""), set, noFinding("e1", "Поставка канцелярских товаров", ""))
	require.Equal(t, entities.QualificationUnknown, facts.Conditions[softwareIndex].Verdict)
	single := EvidenceSet{Complete: true, Fragments: set.Fragments[:2]}
	facts = ApplyFindings(unknownSoftware(""), single, noFinding("e1", "Поставка канцелярских товаров", ""))
	require.Equal(t, entities.QualificationNo, facts.Conditions[softwareIndex].Verdict)
}

func TestSubjectFirstNoFromRoseltorgProcedureKeepsLotDocumentChecks(t *testing.T) {
	const procedure = "Услуги по обслуживанию территории комплекса"
	card := roseltorgLot("Юг. Сочи", procedure)
	for name, tc := range map[string]struct {
		text    string
		limited bool
	}{
		"unread lot document":  {"", true},
		"software in document": {"Предмет закупки: Лицензия Киберщит 1", false},
	} {
		t.Run(name, func(t *testing.T) {
			input := entities.QualificationInput{Card: card, CardVersion: "card-v1"}
			doc := DocumentText{
				File: entities.QualificationDocument{
					File:   entities.ProcurementFile{ID: "d", Name: "lot.docx", LotID: "1"},
					Object: &entities.ProcurementObject{SHA256: "x"},
				},
				Text: tc.text, Limited: tc.limited,
			}
			evidence := BuildEvidence(input, []DocumentText{doc})
			facts := CheckCard(card, time.Time{})
			require.Equal(t, entities.QualificationUnknown, facts.Conditions[softwareIndex].Verdict)
			var procedureID string
			for _, fragment := range evidence.Fragments {
				if fragment.procedureSubject {
					procedureID = fragment.ID
				}
			}
			require.NotEmpty(t, procedureID)
			facts = ApplyFindings(facts, evidence, noFinding(procedureID, procedure, "1"))
			require.NotEqual(t, entities.QualificationNo, facts.Conditions[softwareIndex].Verdict)
			require.Equal(t, entities.QualificationUnknown, facts.Conditions[softwareIndex].Verdict)
		})
	}
	// Without a conflicting or unread document the same answer is accepted.
	evidence := BuildEvidence(entities.QualificationInput{Card: card, CardVersion: "card-v1"}, nil)
	facts := CheckCard(card, time.Time{})
	var procedureID string
	for _, fragment := range evidence.Fragments {
		if fragment.procedureSubject {
			procedureID = fragment.ID
		}
	}
	facts = ApplyFindings(facts, evidence, noFinding(procedureID, procedure, "1"))
	require.Equal(t, entities.QualificationNo, facts.Conditions[softwareIndex].Verdict)
}

func TestSubjectFirstMarksUnacceptedOutcomes(t *testing.T) {
	for _, content := range []string{
		`{"software_subject":"unknown","mixed":false,"reason":"неясно","evidence":""}`,
		`{"software_subject":"yes","mixed":true,"reason":"смесь","evidence":"Лицензия Альфа-Учёт"}`,
		`{"software_subject":"no","mixed":false,"reason":"товары","evidence":"Поставка канцтоваров"}`,
	} {
		require.Contains(t, applySubject(t, content).Note, subjectFirstCohortNote)
	}
	require.NotContains(t, applySubject(
		t,
		`{"software_subject":"yes","mixed":false,"reason":"л","evidence":"Лицензия Альфа-Учёт"}`,
	).Note, subjectFirstCohortNote)
}

func TestSubjectFirstVetoAndMixedAreReported(t *testing.T) {
	set := subjectEvidence()
	finding := ModelFinding{Code: entities.QualificationSoftware, Verdict: entities.QualificationNo, LotID: "1"}
	require.True(t, SubjectFirstVeto(finding, set))
	finding.Verdict = entities.QualificationYes
	require.False(t, SubjectFirstVeto(finding, set))
	classifier := newTestSubjectClassifier(t, subjectReply(
		`{"software_subject":"yes","mixed":true,"reason":"смесь","evidence":"Лицензия Альфа-Учёт"}`))
	findings, _, err := classifier.Classify(t.Context(), ModelRequest{
		Evidence: set, Criteria: []string{entities.QualificationSoftware}, LotID: "1",
	})
	require.NoError(t, err)
	require.True(t, findings[0].Mixed)
	require.Equal(t, entities.QualificationUnknown, findings[0].Verdict)
}

func TestSubjectQuoteMinRunes(t *testing.T) {
	for lineRunes, want := range map[int]int{1: 1, 30: 15, 31: 16, 79: 40, 80: 40, 200: 40, 1000: 40} {
		require.Equal(t, want, subjectQuoteMinRunes(lineRunes), lineRunes)
	}
}

func TestSubjectFirstNoQuoteLengthBoundaries(t *testing.T) {
	long := strings.Repeat("Поставка", 25) // 200 runes, no spaces: thresholds count without spaces
	require.Equal(t, 200, utf8.RuneCountInString(long))
	short := "Поставка канцелярских товаров!" // 30 runes
	require.Equal(t, 30, utf8.RuneCountInString(short))
	set := EvidenceSet{Complete: true, Fragments: []EvidenceFragment{
		{ID: "e1", Source: cardTitleSource, Text: long},
		{ID: "e2", Source: "card.lots.items", LotID: "1", Text: short},
		{ID: "e3", Source: "card.Описание", Text: strings.Repeat("Описание", 25)},
	}}
	runes := []rune(long)
	check := func(id, quote string) entities.QualificationVerdict {
		facts := ApplyFindings(unknownSoftware("1"), set, noFinding(id, quote, "1"))
		return facts.Conditions[softwareIndex].Verdict
	}
	require.Equal(t, entities.QualificationNo, check("e1", string(runes[:40])), "40 of 200 is enough")
	require.Equal(t, entities.QualificationUnknown, check("e1", string(runes[:39])), "39 of 200 is not")
	require.Equal(t, entities.QualificationNo, check("e1", string(runes[100:140])), "any substring counts")
	require.Equal(t, entities.QualificationUnknown, check("e2", string([]rune(short)[:10])), "10 of 30 is not")
	require.Equal(t, entities.QualificationNo, check("e2", string([]rune(short)[:15])), "15 of 30 is enough")
	require.Equal(t, entities.QualificationUnknown, check("e3", strings.Repeat("Описание", 5)), "description never")
}

func TestSubjectFirstNoQuoteNormalisation(t *testing.T) {
	set := EvidenceSet{Complete: true, Fragments: []EvidenceFragment{
		{ID: "e1", Source: cardTitleSource, Text: "Поставка бумаги офисной для нужд учреждения"},
		{ID: "e2", Source: "card.lots.items", LotID: "1", Text: "Бумага офисная А4 (60 шт)\nописание: плотная"},
		{ID: "e3", Source: "card.lots.items", LotID: "1", Text: "Насос"},
		{ID: "e4", Source: "card.Описание", Text: "Поставка бумаги для нужд департамента"},
		{ID: "e5", Source: "card.lots.items", LotID: "1", Text: "Бумага офисная"},
	}}
	for name, tc := range map[string]struct {
		id, quote string
		want      entities.QualificationVerdict
	}{
		"label prefix":            {"e1", "название: Поставка бумаги офисной для нужд", entities.QualificationNo},
		"label prefix uppercase":  {"e1", "Название:  ПОСТАВКА БУМАГИ ОФИСНОЙ ДЛЯ НУЖД", entities.QualificationNo},
		"position label":          {"e2", "позиция: Бумага офисная А4", entities.QualificationNo},
		"quantity brackets":       {"e2", "Бумага офисная А4 (60 шт)", entities.QualificationNo},
		"label and brackets":      {"e2", "позиция: Бумага офисная А4 (60 шт)", entities.QualificationNo},
		"quotes and dot":          {"e1", "«Поставка бумаги офисной для нужд учреждения».", entities.QualificationNo},
		"ascii quotes and spaces": {"e1", ` "Поставка бумаги офисной для нужд учреждения" `, entities.QualificationNo},
		"five rune line":          {"e3", "Насос", entities.QualificationNo},
		"too short for the floor": {"e5", "Бумага", entities.QualificationUnknown},
		"description of position": {"e2", "описание: плотная", entities.QualificationUnknown},
		"general description":     {"e4", "Поставка бумаги для нужд департамента", entities.QualificationUnknown},
		"label alone":             {"e1", "название:", entities.QualificationUnknown},
		"not in the line":         {"e1", "Поставка оборудования для нужд", entities.QualificationUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			facts := ApplyFindings(unknownSoftware("1"), set, noFinding(tc.id, tc.quote, "1"))
			require.Equal(t, tc.want, facts.Conditions[softwareIndex].Verdict)
		})
	}
	require.Equal(t, "бумагаофиснаяа4", cleanSubjectQuote("Позиция: «Бумага  офисная А4» (60 шт)"))
}

func TestSubjectFirstQuotesInsideTheValueAreIgnored(t *testing.T) {
	set := EvidenceSet{Complete: true, Fragments: []EvidenceFragment{
		{ID: "e1", Source: cardTitleSource, Text: `Поставка «Фасад»- Мастер аэро для "Ромашка" нужд`},
		{ID: "e2", Source: "card.lots.items", LotID: "1", Text: `Бумага “Альфа” А4 офисная`},
	}}
	licenses := EvidenceSet{Complete: true, Fragments: []EvidenceFragment{
		{ID: "e3", Source: "card.lots.items", LotID: "1", Text: `Лицензия “Альфа” 1C Предприятие`},
	}}
	noVerdict := func(id, quote string) entities.QualificationVerdict {
		return ApplyFindings(unknownSoftware("1"), set, noFinding(id, quote, "1")).Conditions[softwareIndex].Verdict
	}
	require.Equal(t, entities.QualificationNo, noVerdict("e1", "Поставка Фасад- Мастер аэро для Ромашка нужд"))
	require.Equal(t, entities.QualificationNo, noVerdict("e1", "Поставка Фасад-Мастер аэро для Ромашка нужд"))
	require.Equal(
		t,
		entities.QualificationNo,
		noVerdict("e1", "название: Поставка «Фасад»- Мастер аэро для Ромашка нужд"),
	)
	require.Equal(t, entities.QualificationNo, noVerdict("e2", "Бумага Альфа А4 офисная"))
	require.Equal(t, entities.QualificationUnknown, noVerdict("e1", "Фасад- Мастер"), "short part of a long line")
	require.Equal(t, entities.QualificationUnknown, noVerdict("e1", "Поставка Другой мастер аэро для Ромашка нужд"))

	yes := noFinding("e3", "Лицензия Альфа 1C Предприятие", "1")
	yes[0].Verdict = entities.QualificationYes
	facts := ApplyFindings(unknownSoftware("1"), licenses, yes)
	require.Equal(t, entities.QualificationYes, facts.Conditions[softwareIndex].Verdict)
	yes[0].Evidence[0].Quote = "Лицензия Омега"
	facts = ApplyFindings(unknownSoftware("1"), licenses, yes)
	require.Equal(t, entities.QualificationUnknown, facts.Conditions[softwareIndex].Verdict)
}

func TestSubjectFindingResolvesQuoteIDIgnoringQuotes(t *testing.T) {
	fragments := []EvidenceFragment{{ID: "e7", Source: cardTitleSource, Text: `Поставка «Фасад»- Мастер аэро`}}
	finding, err := subjectFinding(
		`{"software_subject":"no","mixed":false,"reason":"товары","evidence":"название: Поставка Фасад- Мастер аэро"}`,
		"", fragments)
	require.NoError(t, err)
	require.Equal(t, "e7", finding.Evidence[0].ID)
}

func TestSubjectFirstNoBreakSpacesNegationAndShortYes(t *testing.T) {
	nbsp := EvidenceSet{Complete: true, Fragments: []EvidenceFragment{
		{ID: "e1", Source: "card.lots.items", LotID: "1", Text: "Бумага офисная А4 плотная"},
	}}
	for _, quote := range []string{"Бумага офисная А4 плотная", "Бумага офисная А4 плотная", "позиция: Бумага офисная А4 плотная"} {
		facts := ApplyFindings(unknownSoftware("1"), nbsp, noFinding("e1", quote, "1"))
		require.Equal(t, entities.QualificationNo, facts.Conditions[softwareIndex].Verdict, quote)
	}
	require.Equal(t, "бумагаофиснаяа4", cleanSubjectQuote("позиция: Бумага офисная А4 (60 шт)"))

	negated := EvidenceSet{Complete: true, Fragments: []EvidenceFragment{
		{ID: "e1", Source: cardTitleSource, Text: `Поставка "ПО" не требуется`},
	}}
	yes := noFinding("e1", "Поставка ПО", "1")
	yes[0].Verdict = entities.QualificationYes
	facts := ApplyFindings(unknownSoftware("1"), negated, yes)
	require.Equal(t, entities.QualificationUnknown, facts.Conditions[softwareIndex].Verdict)
	plain := EvidenceSet{Complete: true, Fragments: []EvidenceFragment{
		{ID: "e1", Source: cardTitleSource, Text: `Поставка "ПО" для учреждения`},
	}}
	require.Equal(t, entities.QualificationYes,
		ApplyFindings(unknownSoftware("1"), plain, yes).Conditions[softwareIndex].Verdict)

	short := EvidenceSet{Complete: true, Fragments: []EvidenceFragment{
		{ID: "e1", Source: cardTitleSource, Text: "Лицензия ПО 1"},
	}}
	yes[0].Evidence[0].Quote = "ПО 1"
	require.Equal(t, entities.QualificationUnknown,
		ApplyFindings(unknownSoftware("1"), short, yes).Conditions[softwareIndex].Verdict, "3 runes")
	yes[0].Evidence[0].Quote = "ПО 12"
	short.Fragments[0].Text = "Лицензия ПО 12"
	require.Equal(t, entities.QualificationYes,
		ApplyFindings(unknownSoftware("1"), short, yes).Conditions[softwareIndex].Verdict, "4 runes")
}

func TestSubjectFirstNoQuoteChecksEveryNameLine(t *testing.T) {
	const title = "Поставка химических реактивов и расходных материалов для лаборатории"
	set := EvidenceSet{Complete: true, Fragments: []EvidenceFragment{
		{ID: "e1", Source: cardTitleSource, Text: title + ", в том числе полисорбат 20"},
		{ID: "e2", Source: "card.lots.items", LotID: "1", Text: "Полисорбат 20"},
		{ID: "e3", Source: "card.Описание", Text: "Масло макадамии для испытаний"},
		{ID: "e4", Source: "card.lots.items", LotID: "1", Text: "Масло макадамии"},
	}}
	verdict := func(id, quote string) entities.QualificationVerdict {
		finding := noFinding(id, quote, "1")
		return ApplyFindings(unknownSoftware("1"), set, finding).Conditions[softwareIndex].Verdict
	}
	// The quote sits in the long title (too short for it) and in the short position name (whole).
	require.Equal(t, entities.QualificationNo, verdict("e1", "Полисорбат 20"))
	require.Equal(t, entities.QualificationNo, verdict("e2", "Полисорбат 20"))
	// The model named the description, the position name still fits.
	require.Equal(t, entities.QualificationNo, verdict("e3", "Масло макадамии"))
	// Only the description holds it, or the long title with a short quote.
	require.Equal(t, entities.QualificationUnknown, verdict("e3", "Масло макадамии для испытаний"))
	require.Equal(t, entities.QualificationUnknown, verdict("e1", "химических реактивов"))
}

// A "no" quote that reads like a service, support or rights phrase may hide software, so it is
// not accepted; a specific non-software subject still is.
func TestDescribesNonSoftwareSubject(t *testing.T) {
	for _, quote := range []string{
		"Сопровождение программ", "Сопровождение системы", "Техническое сопровождение СЭД",
		"Абонентское обслуживание", "Предоставление права использования", "Продление права использования",
		"Передача неисключительных прав", "Права на использование", "Хостинг", "Обслуживание сайта",
		"Поддержка сайта", "Доработка", "Информационно-технологическое сопровождение",
		"Электронная подпись", "Ключи активации", "Обслуживание", "Сервисное обслуживание",
	} {
		require.False(t, describesNonSoftwareSubject(quote), quote)
	}
	for _, quote := range []string{"Сопровождение автомобилей", "Обслуживание лифтов", "Ремонт кровли здания"} {
		require.True(t, describesNonSoftwareSubject(quote), quote)
	}
}

// An IT marker anywhere in a "no" quote sends the lot to the general path, however specific the
// other words are; ordinary subjects with look-alike words are still accepted.
func TestDescribesNonSoftwareSubjectMarkers(t *testing.T) {
	for _, quote := range []string{
		"Сопровождение программного обеспечения", "Обслуживание программного обеспечения",
		"Разработка программного обеспечения", "Сопровождение 1С", "Абонентское обслуживание 1С:Бухгалтерия",
		"Сопровождение программы для ЭВМ", "Неисключительные права на программы для ЭВМ",
		"Продление лицензий Касперский", "Право использования антивируса", "Продление антивирусной защиты",
		"Хостинг сервера", "Обслуживание сервера", "Сопровождение баз данных", "Электронная подпись руководителя",
		"Сопровождение электронного документооборота", "Сопровождение КонсультантПлюс",
		"Справочно-правовая система Консультант", "Сопровождение АСУ", "Облачное хранилище",
		"Ключ активации Windows", "Система Гарант", "Обслуживание ЭЦП",
	} {
		require.False(t, describesNonSoftwareSubject(quote), quote)
	}
	for _, quote := range []string{
		"Сопровождение автомобилей", "Обслуживание лифтов", "Система вентиляции", "Ремонт системы отопления",
		"Ключи гаечные", "Электронные весы", "Программа обучения", "Передача электроэнергии",
		"Подписка на периодические издания", "Правила охраны труда, обучение", "Ключевые показатели эффективности",
	} {
		require.True(t, describesNonSoftwareSubject(quote), quote)
	}
}

func TestSubjectNoQuoteRejectionReasons(t *testing.T) {
	set := EvidenceSet{Complete: true, Fragments: []EvidenceFragment{
		{ID: "e1", Source: "card.lots.items", LotID: "1", Text: "Сопровождение программного обеспечения"},
		{ID: "e2", Source: "card.lots.items", LotID: "1", Text: "Оказание услуг"},
		{ID: "e3", Source: "card.lots.items", LotID: "1", Text: "Ремонт кровли здания"},
	}}
	reason := func(quote string) string {
		return SubjectNoQuoteRejection(noFinding("e1", quote, "1")[0], set)
	}
	require.Equal(t, quoteRejectedMarker, reason("Сопровождение программного обеспечения"))
	// Software in another position of the lot is a marker for every quote of that lot.
	require.Equal(t, quoteRejectedMarker, reason("Оказание услуг"))
	plain := EvidenceSet{Complete: true, Fragments: []EvidenceFragment{
		{ID: "e2", Source: "card.lots.items", LotID: "1", Text: "Оказание услуг"},
	}}
	require.Equal(t, quoteRejectedStoplist, SubjectNoQuoteRejection(noFinding("e2", "Оказание услуг", "1")[0], plain))
	require.Equal(t, quoteRejectedMarker, reason("Ремонт дорог общего пользования"))
	require.Equal(t, quoteRejectedNoMatch,
		SubjectNoQuoteRejection(noFinding("e3", "Ремонт дорог общего пользования", "1")[0],
			EvidenceSet{Complete: true, Fragments: set.Fragments[2:]}))
	// The quote is harmless, but the software position of the same lot is a marker.
	require.Equal(t, quoteRejectedMarker, reason("Ремонт кровли здания"))
	require.Empty(t, SubjectNoQuoteRejection(ModelFinding{Verdict: entities.QualificationYes}, set))
	clean := EvidenceSet{Complete: true, Fragments: set.Fragments[2:]}
	require.Empty(t, SubjectNoQuoteRejection(noFinding("e3", "Ремонт кровли здания", "1")[0], clean))
}

//nolint:gochecknoglobals // Fixed read-only test fixture.
var realSoftwareNames = []string{
	"Подписка Microsoft 365", "Поставка Microsoft Office 2021", "Microsoft Windows 11 Pro",
	"Продление подписки Adobe Creative Cloud", "Техническая поддержка Битрикс24", "Сопровождение СБИС",
	"Сопровождение Тензор", "Продление Directum RX", "Поставка ESET NOD32", "Продление ViPNet",
	"СКЗИ ViPNet Client", "Техническая поддержка SAP", "Postgres Pro Enterprise", "Поставка РЕД ОС",
	"Подписка МойОфис", "Продление Р7-Офис", "Яндекс 360 для бизнеса", "Подписка на облако Яндекс",
	"Гранд-Смета", "Сопровождение ПК Смета", "Астрал Отчет", "Подписка на сервис Контур.Фокус",
	"Право использования ПО Контур", "Сопровождение ЕГАИС", "Сопровождение ФГИС Меркурий", "Сопровождение МИС",
	"Сопровождение АРМ", "Сопровождение СУФД", "Доступ к ЭБС Лань", "Доступ к ЭТП", "Тариф на ЭТП",
	"Модернизация ЦОД", "Изготовление КЭП", "Выпуск УКЭП", "Носитель Рутокен Lite", "SSL-сертификат",
	"Сертификат SSL", "Разработка мобильного приложения", "Создание веб-портала",
	"Сопровождение интернет-портала", "Внедрение CRM", "Доработка конфигурации",
	"Аренда виртуальной инфраструктуры", "Услуги дата-центра", "Колокация оборудования", "Виртуальная АТС",
	"IP-телефония", "Техподдержка ИТ-инфраструктуры", "Сопровождение информационного ресурса",
	"Сопровождение автоматизированной системы", "Обновление справочной системы", "Сопровождение Консультант",
	"Сопровождение Гаранта", "Разработка нейросети", "Software license renewal", "Электронный журнал",
	"Электронная библиотечная система", "Доступ к системе Антиплагиат", "Электронная торговая площадка",
	"Доступ к Scopus", "Сопровождение ПО Парус", "Сопровождение программного обеспечения",
	"Сопровождение 1С", "Хостинг сервера", "Продление лицензий Касперский", "Сопровождение баз данных",
	"Электронная подпись руководителя", "Облачное хранилище", "Сопровождение Гарант", "Сопровождение Гарантом",
}

//nolint:gochecknoglobals // Fixed read-only test fixture.
var plainSubjectNames = []string{
	"Сопровождение автомобилей", "Обслуживание лифтов", "Система вентиляции", "Ремонт системы отопления",
	"Ключи гаечные", "Электронные весы", "Программа обучения водителей", "Передача электроэнергии",
	"Подписка на газеты", "Гарантийный ремонт автомобиля", "Гарантийное обслуживание котлов",
	"Банковская гарантия", "Ремонт доменной печи", "Сервировка стола", "Поставка сайдинга",
	"Изготовление ключей", "Поставка продуктов питания", "Ремонт кровли здания", "Поставка бумаги A4 (60 шт)",
	"Поставка ГОСТ 123 труб, 20 kg", "Услуги по ремонту дорог",
}

func TestRealSoftwareNamesAreNotSubjectQuotes(t *testing.T) {
	for _, name := range realSoftwareNames {
		require.False(t, describesNonSoftwareSubject(name), name)
		set := EvidenceSet{Complete: true, Fragments: []EvidenceFragment{
			{ID: "e1", Source: "card.lots.items", LotID: "1", Text: name},
		}}
		facts := ApplyFindings(unknownSoftware("1"), set, noFinding("e1", name, "1"))
		require.Equal(t, entities.QualificationUnknown, facts.Conditions[softwareIndex].Verdict, name)
	}
}

func TestPlainSubjectNamesStayAccepted(t *testing.T) {
	for _, name := range plainSubjectNames {
		require.True(t, describesNonSoftwareSubject(name), name)
		set := EvidenceSet{Complete: true, Fragments: []EvidenceFragment{
			{ID: "e1", Source: "card.lots.items", LotID: "1", Text: name},
		}}
		facts := ApplyFindings(unknownSoftware("1"), set, noFinding("e1", name, "1"))
		require.Equal(t, entities.QualificationNo, facts.Conditions[softwareIndex].Verdict, name)
	}
}

// The marker is looked for in the whole name line, not only in the quote.
func TestSubjectMarkerInWholeLine(t *testing.T) {
	for _, tc := range []struct{ line, quote string }{
		{"Хостинг сайта: аренда вычислительных мощностей для размещения", "аренда вычислительных мощностей для размещения"},
		{"Обслуживание рабочих станций и серверов", "Обслуживание рабочих станций"},
		{"Поставка мебели для офиса ПО договору", "Поставка мебели для офиса"},
	} {
		set := EvidenceSet{Complete: true, Fragments: []EvidenceFragment{
			{ID: "e1", Source: "card.lots.items", LotID: "1", Text: tc.line},
		}}
		finding := noFinding("e1", tc.quote, "1")
		facts := ApplyFindings(unknownSoftware("1"), set, finding)
		require.Equal(t, entities.QualificationUnknown, facts.Conditions[softwareIndex].Verdict, tc.line)
		require.Equal(t, quoteRejectedMarker, SubjectNoQuoteRejection(finding[0], set), tc.line)
	}
}

func TestSubjectNoQuoteRejectionMostSpecificAndExtraReasons(t *testing.T) {
	set := EvidenceSet{Complete: true, Fragments: []EvidenceFragment{
		{ID: "e1", Source: "card.lots.items", LotID: "1", Text: "Оказание услуг"},
		{ID: "e2", Source: "card.lots.items", LotID: "1", Text: "Сопровождение 1С"},
		{ID: "e3", Source: "card.lots.items", LotID: "1", Text: "Ремонт кровли здания"},
	}}
	two := func(first, second string) ModelFinding {
		finding := noFinding("e1", first, "1")[0]
		finding.Evidence = append(finding.Evidence, ModelCitation{ID: "e1", Quote: second})
		return finding
	}
	require.Equal(t, quoteRejectedMarker, SubjectNoQuoteRejection(two("Оказание услуг", "Сопровождение 1С"), set))
	plain := EvidenceSet{Complete: true, Fragments: []EvidenceFragment{set.Fragments[0], set.Fragments[2]}}
	require.Equal(t, quoteRejectedStoplist,
		SubjectNoQuoteRejection(two("Ремонт дорог общего пользования", "Оказание услуг"), plain))

	several := EvidenceSet{Complete: true, Fragments: []EvidenceFragment{
		{ID: "e1", Source: "card.lots.items", LotID: "1", Text: "Ремонт кровли здания"},
		{ID: "e2", Source: "card.lots.items", LotID: "2", Text: "Ремонт кровли здания"},
	}}
	require.Equal(t, quoteRejectedAmbiguous,
		SubjectNoQuoteRejection(noFinding("e1", "Ремонт кровли здания", "")[0], several))

	veto := EvidenceSet{Complete: true, Fragments: []EvidenceFragment{
		{ID: "e1", Source: "card.lots.items", LotID: "1", Text: "Ремонт кровли здания"},
		{ID: "e2", Source: "doc.txt", LotID: "1", document: true,
			Text: "Передача права использования программного обеспечения"},
	}}
	require.Equal(t, quoteRejectedVeto, SubjectNoQuoteRejection(noFinding("e1", "Ремонт кровли здания", "1")[0], veto))

	unread := EvidenceSet{Complete: true, incompleteDocumentLots: []string{"1"}, Fragments: set.Fragments[2:]}
	require.Equal(t, quoteRejectedUnreadDocs,
		SubjectNoQuoteRejection(noFinding("e3", "Ремонт кровли здания", "1")[0], unread))
}

// Subjects of software, IT, information security and data work that a "no" must never prove,
// whatever the wording: stem families, capital abbreviations in an all-capital title, typos.
//
//nolint:gochecknoglobals // Fixed read-only test fixture.
var softwareLikeSubjectNames = []string{
	"Автоматизация бухгалтерского учёта", "Цифровая трансформация учреждения", "Создание цифровой платформы",
	"Разработка системы искусственного интеллекта", "Разработка чат-бота", "Нейронная сеть", "Машинное обучение",
	"Услуги бизнес-аналитики", "Видеоаналитика", "Мониторинг сети и рабочих станций",
	"Поставка операционной системы", "Операционная система «Астра Линукс»", "Операционная система Альт",
	"Поставка дистрибутива операционной системы", "Ключ продукта для операционной системы", "Поставка токенов",
	"Хранилище данных", "Система хранения данных", "Резервное копирование данных", "Обработка персональных данных",
	"Средства защиты информации", "Обеспечение информационной безопасности", "Поставка межсетевого экрана",
	"Поставка средств криптографической защиты", "Аттестация объекта информатизации", "Интеграция с Госуслугами",
	"Разработка личного кабинета", "Платформа дистанционного обучения", "Видеоконференцсвязь",
	"Корпоративная почта", "Аренда вычислительных мощностей", "Удалённый рабочий стол", "Терминальный доступ",
	"Облако", "Разработка программ", "Обучающая программа", "Программа «Смета»", "Компьютерная программа",
	"Сопровождение «Парус-Бюджет»", "Сопровождение системы «Дело»", "Сопровождение модуля «Зарплата»",
	"Поставка програмного обеспечения", "ТЕХНИЧЕСКАЯ ПОДДЕРЖКА ПРОГРАМНОГО ОБЕСПЕЧЕНИЯ", "ПОСТАВКА ОС АСТРА",
	"ПОСТАВКА СЗИ", "ПОСТАВКА СУБД", "ПОСТАВКА САПР КОМПАС", "ПОДДЕРЖКА ВКС",
	"ПОДКЛЮЧЕНИЕ К СМЭВ", "ИНТЕГРАЦИЯ С ЕСИА", "ПОСТАВКА СХД", "ОБСЛУЖИВАНИЕ ККТ",
}

// Plain subjects, some with a look-alike word, that a "no" may prove.
//
//nolint:gochecknoglobals // Fixed read-only test fixture.
var everydaySubjectNames = []string{
	"Сопровождение автомобилей", "Обслуживание лифтов", "Система вентиляции", "Ремонт системы отопления",
	"Ключи гаечные", "Электронные весы", "Программа обучения водителей", "Передача электроэнергии",
	"Подписка на газеты", "Гарантийный ремонт автомобиля", "Банковская гарантия", "Ремонт доменной печи",
	"Поставка сайдинга", "Изготовление ключей", "Поставка продуктов питания", "Ремонт кровли здания",
	"Поставка бензина АИ-92 для УАЗ", "Поставка шин для КАМАЗ", "Поставка АКБ", "Поставка СИЗ",
	"ПОСТАВКА ТБО КОНТЕЙНЕРОВ", "Поставка ПЦР тест-систем ИФА", "Поставка СИП 4х16", "Поставка ДТ для КРС",
	"Поставка МФУ", "Поставка ЗИП", "Разработка ТЗ на ремонт", "Услуги МБДОУ", "Поставка по ФЗ", "Страхование ОСАГО",
	"Услуги ГАУЗ", "Поставка ЖБИ", "Ремонт ПГС", "Строительство ФОК", "Ремонт ГВС", "Поставка аппаратов ИВЛ",
}

func TestSoftwareLikeSubjectsAreNeverNoQuotes(t *testing.T) {
	for _, name := range softwareLikeSubjectNames {
		require.False(t, describesNonSoftwareSubject(name), name)
		set := EvidenceSet{Complete: true, Fragments: []EvidenceFragment{
			{ID: "e1", Source: "card.lots.items", LotID: "1", Text: name},
		}}
		facts := ApplyFindings(unknownSoftware("1"), set, noFinding("e1", name, "1"))
		require.Equal(t, entities.QualificationUnknown, facts.Conditions[softwareIndex].Verdict, name)
	}
}

func TestEverydaySubjectsAreAcceptedAsNoQuotes(t *testing.T) {
	for _, name := range everydaySubjectNames {
		require.True(t, describesNonSoftwareSubject(name), name)
		set := EvidenceSet{Complete: true, Fragments: []EvidenceFragment{
			{ID: "e1", Source: "card.lots.items", LotID: "1", Text: name},
		}}
		facts := ApplyFindings(unknownSoftware("1"), set, noFinding("e1", name, "1"))
		require.Equal(t, entities.QualificationNo, facts.Conditions[softwareIndex].Verdict, name)
	}
}

// A marker anywhere in the text of the lot (title, subject, any position or description) rejects
// a "no" whose own quote is harmless.
func TestSubjectMarkerAnywhereInTheLotText(t *testing.T) {
	for _, tc := range []struct {
		name      string
		fragments []EvidenceFragment
	}{
		{"description of the position", []EvidenceFragment{
			{ID: "e1", Source: "card.lots.items", LotID: "1", Text: "Поставка ноутбуков\nс ОС Windows 11 Pro"}}},
		{"another position", []EvidenceFragment{
			{ID: "e1", Source: "card.lots.items", LotID: "1", Text: "Поставка камер"},
			{ID: "e2", Source: "card.lots.items", LotID: "1", Text: "Камера\nПО Macroscop"}}},
		{"the card title", []EvidenceFragment{
			{ID: "e0", Source: "card.title", Text: "Сопровождение СБИС и поставка бумаги"},
			{ID: "e1", Source: "card.lots.items", LotID: "1", Text: "Поставка бумаги"}}},
	} {
		set := EvidenceSet{Complete: true, Fragments: tc.fragments}
		quote := map[string]string{
			"description of the position": "Поставка ноутбуков", "another position": "Поставка камер",
			"the card title": "Поставка бумаги",
		}[tc.name]
		finding := noFinding("e1", quote, "1")
		facts := ApplyFindings(unknownSoftware("1"), set, finding)
		require.Equal(t, entities.QualificationUnknown, facts.Conditions[softwareIndex].Verdict, tc.name)
		require.Equal(t, quoteRejectedMarker, SubjectNoQuoteRejection(finding[0], set), tc.name)
	}
}

//nolint:gochecknoglobals // Fixed read-only test fixture.
var wideSoftwareNames = []string{
	"Передача неисключительных прав на использование электронной системы «Госфинансы ВИП-версия»",
	"Передача неисключительных прав на использование электронной системы \"Главная медсестра\"",
	"Неисключительные права на использование программного комплекса",
	"Техподдержка СМЭВу", "Доработка АРМов", "Обслуживание ЕГАИСе", "Защита ИСПДн", "Обслуживание АТСки",
	"Развитие ЕСМЭВ", "Поставка РИС", "Внедрение РМИС", "Доступ к ЕБС", "Работа в ЕИАС", "техподдержка смэв",
	"Подключение к ЕСИА", "Сопровождение ЕГИСЗ",
}

//nolint:gochecknoglobals // Fixed read-only test fixture.
var wideNonSoftwareNames = []string{
	"Поставка бумаги", "Ремонт кровли", "Поставка продуктов питания", "Поставка ПОстельного белья",
	"Услуги ИСтории болезни", "Ремонт тепловой системы", "Поставка электронных весов",
	"Передача в аренду помещения",
}

func TestWideMarkersRejectSoftware(t *testing.T) {
	for _, name := range wideSoftwareNames {
		require.False(t, describesNonSoftwareSubject(name), name)
	}
}

func TestWideMarkersKeepPlainSubjects(t *testing.T) {
	for _, name := range wideNonSoftwareNames {
		require.True(t, describesNonSoftwareSubject(name), name)
	}
}

// The property label "description: " is put in front of the value by the evidence builder: it
// is not text of the lot and must not make the lot a software one.
func TestPropertyLabelIsNotAMarker(t *testing.T) {
	for _, key := range []string{"description", "Description"} {
		set := EvidenceSet{Complete: true, Fragments: []EvidenceFragment{
			{ID: "e1", Source: "card.lots.items", LotID: "1", Text: "Поставка бумаги"},
			{ID: "e2", Source: "card." + key, Text: key + ": Бумага офисная"},
		}}
		require.False(t, lotTextHasMarker(set, "1"), key)
	}
	set := EvidenceSet{Complete: true, Fragments: []EvidenceFragment{
		{ID: "e1", Source: "card.lots.items", LotID: "1", Text: "Поставка бумаги"},
		{ID: "e2", Source: "card.description", Text: "description: Лицензия Windows"},
	}}
	require.True(t, lotTextHasMarker(set, "1"))
	set.Fragments[1].Text = "description: Работа с ЕГАИСе"
	require.True(t, lotTextHasMarker(set, "1"))
}

func TestPropertyValueCutsOnlyExactLabel(t *testing.T) {
	first := EvidenceFragment{Source: "card.description", Text: "description: Поставка: ноутбуки"}
	next := EvidenceFragment{Source: "card.description", Text: "Лицензия Windows: 10 шт"}

	require.Equal(t, "Поставка: ноутбуки", subjectPropertyValue(first, first.Text))
	require.Equal(t, "Лицензия Windows: 10 шт", subjectPropertyValue(next, next.Text))

	var out strings.Builder
	writeSubjectFragment(&out, first)
	writeSubjectFragment(&out, next)
	require.Equal(t, "описание: Поставка: ноутбуки\nописание: Лицензия Windows: 10 шт\n", out.String())
}

func TestCapitalITAbbreviationEndings(t *testing.T) {
	for _, token := range []string{"СМЭВу", "АРМов", "ИСПДн", "АТСки", "ЕГАИСе", "СМЭВ", "ИСПДН",
		"АРМОВ", "СЭДА", "СЭДОВ", "ГИСА", "ФГИСЕ", "ЕИСОМ", "СКУДА", "СХДА", "ЦОДА", "КЭПОВ", "РМИСА", "ЕИАСА", "СМЭВУ", "ЕГАИСЕ"} {
		require.True(t, capitalITAbbreviation(token), token)
	}
	for _, token := range []string{"ОСИ", "ОСА", "ЭБУ", "ЭПУ", "ПКИ", "ПОУ", "МИСИ", "АРМА", "ТОиР", "ТОИР", "ПОставка", "РИСА"} {
		require.False(t, capitalITAbbreviation(token), token)
	}
}

func TestCapitalITAbbreviationUpperEndingsInTitle(t *testing.T) {
	for _, text := range []string{"ДОРАБОТКА АРМОВ", "СОПРОВОЖДЕНИЕ СЭДА", "ОБНОВЛЕНИЕ ГИСА", "РАБОТА В ФГИСЕ", "ИНТЕГРАЦИЯ С ЕИСОМ",
		"МОДЕРНИЗАЦИЯ СКУДА", "РАСШИРЕНИЕ СХДА", "СОЗДАНИЕ ЦОДА", "ВЫПУСК КЭПОВ", "СОПРОВОЖДЕНИЕ РМИСА", "ДОРАБОТКА ЕИАСА",
		"ПОДКЛЮЧЕНИЕ К СМЭВУ", "РАБОТЫ В ЕГАИСЕ", "ЗАЩИТА ИСПДН", "ДОРАБОТКА СЭДОВ", "ПОСТАВКА АТСКИ"} {
		require.True(t, subjectTokenMarker(text), text)
	}
	for _, text := range []string{"РЕМОНТ ОСИ", "ЗАПЧАСТИ ЭПУ", "ООО АРМА", "ПКИ", "МИСИ", "ОСА", "ЭБУ", "ПОУ", "ИСЫ", "ИИН", "ПОСТАВКА МИСКИ"} {
		require.False(t, subjectTokenMarker(text), text)
	}
}
