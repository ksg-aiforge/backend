package qualification

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

func TestApplyFindingsChecksScopeAndCoverage(t *testing.T) {
	quote := "Для участия достаточно коммерческого предложения"
	evidence := EvidenceSet{Complete: true, Fragments: []EvidenceFragment{
		{ID: "e1", LotID: "first", Source: "notice", Text: quote},
	}}
	facts := CheckCard(entities.ProcurementCard{}, time.Time{})
	facts.LotID = "second"
	finding := ModelFinding{Code: entities.QualificationSubmission, Verdict: entities.QualificationYes,
		LotID: "second", Stage: submissionStage, Evidence: []ModelCitation{{ID: "e1", Quote: quote}}}
	require.Equal(
		t,
		entities.QualificationUnknown,
		ApplyFindings(facts, evidence, []ModelFinding{finding}).Conditions[2].Verdict,
	)
	evidence.Fragments[0].LotID = "second"
	require.Equal(
		t,
		entities.QualificationYes,
		ApplyFindings(facts, evidence, []ModelFinding{finding}).Conditions[2].Verdict,
	)
	evidence.Complete = false
	require.Equal(
		t,
		entities.QualificationYes,
		ApplyFindings(facts, evidence, []ModelFinding{finding}).Conditions[2].Verdict,
	)
}

func TestApplyFindingsRejectsConflictingAndMisScopedEvidence(t *testing.T) {
	open := "Участие открыто для всех поставщиков"
	facts := CheckCard(entities.ProcurementCard{}, time.Time{})
	facts.LotID = "1"
	finding := ModelFinding{
		Code: entities.QualificationSMB, Verdict: entities.QualificationYes, LotID: "1",
		Evidence: []ModelCitation{{ID: "e1", Quote: open}},
	}
	for _, fragments := range [][]EvidenceFragment{
		{{ID: "e1", Text: open + " — нет"}},
		{{ID: "e1", Text: "Лот № 2. " + open}},
		{
			{ID: "e1", Text: open},
			{ID: "e2", LotID: "1", Text: "Закупка только для субъектов МСП"},
		},
	} {
		evidence := EvidenceSet{Complete: true, Fragments: fragments}
		result := ApplyFindings(facts, evidence, []ModelFinding{finding})
		require.Equal(t, entities.QualificationUnknown, result.Conditions[smbIndex].Verdict)
	}
}

func TestApplyFindingsRejectsNegatedQuoteAndConflictInSameFragment(t *testing.T) {
	open := "Участие открыто для всех поставщиков"
	facts := CheckCard(entities.ProcurementCard{}, time.Time{})
	for _, sample := range []struct{ quote, text string }{
		{open + " — нет", open + " — нет"},
		{open, open + ". Закупка только для субъектов МСП."},
	} {
		finding := ModelFinding{
			Code: entities.QualificationSMB, Verdict: entities.QualificationYes,
			Evidence: []ModelCitation{{ID: "e1", Quote: sample.quote}},
		}
		evidence := EvidenceSet{Complete: true, Fragments: []EvidenceFragment{{ID: "e1", Text: sample.text}}}
		result := ApplyFindings(facts, evidence, []ModelFinding{finding})
		require.Equal(t, entities.QualificationUnknown, result.Conditions[smbIndex].Verdict)
	}
}

func TestApplyFindingsRequiresConsistentEvidenceForUnpublishedNMC(t *testing.T) {
	card := entities.ProcurementCard{Properties: map[string]string{"НМЦ": "Не указана"}}
	facts := CheckCard(card, time.Time{})
	evidence := EvidenceSet{Complete: true, Fragments: []EvidenceFragment{
		{ID: "e1", Source: "notice", Text: "Начальная (максимальная) цена: 1 200 000 руб."},
	}}
	result := ApplyFindings(facts, evidence, nil)
	require.False(t, result.PriceAbsent)
	require.Equal(t, entities.QualificationUnknown, result.Conditions[nmcIndex].Verdict)
	require.Contains(t, result.Conditions[nmcIndex].Note, "расходятся")
}

func TestSoftwareTitleRecognizesProductAndUnrelatedPurchase(t *testing.T) {
	for _, sample := range []struct {
		title string
		want  entities.QualificationVerdict
	}{
		{"Лицензии PTAF NGFW", entities.QualificationYes},
		{"Kaspersky Endpoint Security для бизнеса", entities.QualificationYes},
		{"Лицензия Kaspersky Endpoint Security", entities.QualificationYes},
		{"Приобретение лицензий Kaspersky Endpoint Security", entities.QualificationYes},
		{"Лицензия Касперский Endpoint Security", entities.QualificationYes},
		{"Услуга по предоставлению прав на ПО Астра Линукс", entities.QualificationYes},
		{"Услуга по предоставлению прав на ПО: Лицензии Astra Linux Special Edition", entities.QualificationYes},
		{"Предоставление права на использование программного обеспечения сканер уязвимостей", entities.QualificationYes},
		{"Приобретение лицензии PIX Robotics", entities.QualificationYes},
		{"замена линолеума", entities.QualificationNo},
		{"Ремонт кровель", entities.QualificationNo},
		{"Продажа Аккумуляторная батареи – Б/У (307 шт.)", entities.QualificationNo},
		{"Методическая литература", entities.QualificationNo},
		{"Серверы с лицензиями Kaspersky Endpoint Security", entities.QualificationUnknown},
		{"Техническая поддержка Kaspersky Endpoint Security", entities.QualificationYes},
	} {
		t.Run(sample.title, func(t *testing.T) {
			card := entities.ProcurementCard{ProcurementSummary: entities.ProcurementSummary{Title: sample.title}}
			require.Equal(t, sample.want, CheckCard(card, time.Time{}).Conditions[softwareIndex].Verdict)
		})
	}
}

func TestSoftwareFindingRequiresEvidenceForAnUnrelatedSubject(t *testing.T) {
	for _, tc := range []struct {
		name, source, text, quote, other string
		want                             entities.QualificationVerdict
	}{
		{
			name: "complete unrelated title", source: cardTitleSource,
			text: "Поставка офисной мебели", quote: "Поставка офисной мебели", want: entities.QualificationNo,
		},
		{
			name: "complete subject line in document", source: "notice",
			text:  "Информация для поставщиков\nПредмет закупки: Поставка офисной мебели",
			quote: "Предмет закупки: Поставка офисной мебели", want: entities.QualificationNo,
		},
		{
			name: "unrelated words outside subject", source: "notice",
			text: "Сотрудникам доступна методическая литература", quote: "методическая литература",
			want: entities.QualificationUnknown,
		},
		{
			name: "generic document field", source: "notice",
			text: "Наименование: Методическая литература", quote: "Наименование: Методическая литература",
			want: entities.QualificationUnknown,
		},
		{
			name: "short quotation from explicit non-software subject", source: cardTitleSource,
			text: "Поставка офисной мебели и компьютеров", quote: "Поставка офисной мебели",
			want: entities.QualificationNo,
		},
		{
			name: "conflicting ordinary software phrase", source: cardTitleSource,
			text: "Поставка офисной мебели", quote: "Поставка офисной мебели",
			other: "Наименование: Приобретение лицензий Kaspersky Endpoint Security",
			want:  entities.QualificationUnknown,
		},
		{
			name: "conflicting software clue in same title", source: cardTitleSource,
			text: "Поставка офисной мебели и лицензии на Power BI", quote: "Поставка офисной мебели и лицензии на Power BI",
			want: entities.QualificationUnknown,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			finding := ModelFinding{
				Code: entities.QualificationSoftware, Verdict: entities.QualificationNo,
				Evidence: []ModelCitation{{ID: "e1", Quote: tc.quote}},
			}
			evidence := EvidenceSet{
				Complete: true, Fragments: []EvidenceFragment{{ID: "e1", Source: tc.source, Text: tc.text}},
			}
			if tc.other != "" {
				evidence.Fragments = append(evidence.Fragments, EvidenceFragment{ID: "e2", Text: tc.other})
			}
			facts := CheckCard(entities.ProcurementCard{}, time.Time{})
			result := ApplyFindings(facts, evidence, []ModelFinding{finding})
			require.Equal(t, tc.want, result.Conditions[softwareIndex].Verdict)
		})
	}
}

func TestVerifiedCitationToleratesTypographyAndExtraInvalidQuote(t *testing.T) {
	facts := CheckCard(entities.ProcurementCard{}, time.Time{})
	finding := ModelFinding{
		Code: entities.QualificationSMB, Verdict: entities.QualificationYes,
		Evidence: []ModelCitation{
			{ID: "e1", Quote: "участие открыто   для всех поставщиков."},
			{ID: "e2", Quote: "Цитата отсутствует в источнике"},
		},
	}
	evidence := EvidenceSet{Fragments: []EvidenceFragment{
		{ID: "e1", Source: "notice", Text: "УЧАСТИЕ ОТКРЫТО ДЛЯ ВСЕХ ПОСТАВЩИКОВ"},
	}}
	check := ApplyFindings(facts, evidence, []ModelFinding{finding}).Conditions[smbIndex]
	require.Equal(t, entities.QualificationYes, check.Verdict)
	require.Equal(t, "УЧАСТИЕ ОТКРЫТО ДЛЯ ВСЕХ ПОСТАВЩИКОВ", check.Evidence[0].Quote)
}
