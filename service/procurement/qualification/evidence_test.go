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
		entities.QualificationUnknown,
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
