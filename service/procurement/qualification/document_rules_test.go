package qualification

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

func TestDocumentNMC(t *testing.T) {
	for _, tc := range []struct {
		name, text, other string
		complete          bool
		want              entities.QualificationVerdict
		absent, conflict  bool
	}{
		{"exact limit", "НМЦ: 1 000 000,00 руб.", "", true, entities.QualificationYes, false, false},
		{"limits incomplete", "НМЦ: 1 000 000,00 руб.", "", false, entities.QualificationUnknown, false, false},
		{"one kopeck over", "НМЦ: 1 000 000,01 руб.", "", false, entities.QualificationNo, false, false},
		{"explicit absence", "НМЦ не указана. Заказчик запрашивает КП.", "", true, entities.QualificationUnknown, true, false},
		{"absence incomplete", "НМЦ не указана.", "", false, entities.QualificationUnknown, false, false},
		{"conditional absence", "Если НМЦ не указана, запрашивается КП.", "", true, entities.QualificationUnknown, false, false},
		{"absence suffix", "НМЦ не указана в проекте договора.", "", true, entities.QualificationUnknown, false, false},
		{"kopecks after currency", "НМЦ: 1 000 000 руб. 01 коп.", "", true, entities.QualificationUnknown, false, false},
		{"negative amount", "НМЦ: -1000000.01 руб.", "", true, entities.QualificationUnknown, false, false},
		{"amount range", "НМЦ: 900 000 руб. или 1 100 000 руб.", "", true, entities.QualificationUnknown, false, false},
		{"security is not price", "Обеспечение заявки: 1 200 000 руб.", "", true, entities.QualificationUnknown, false, false},
		{"contradicting values", "НМЦ: 1 000 000 руб.", "НМЦ: 1 200 000 руб.", true, entities.QualificationUnknown, false, true},
		{"contradicting absence", "НМЦ не указана.", "НМЦ: 900 000 руб.", true, entities.QualificationUnknown, false, true},
		{"foreign lot", "НМЦ: 1 000 000 руб.", "", true, entities.QualificationYes, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			facts := CheckCard(entities.ProcurementCard{}, time.Time{})
			facts.LotID = "1"
			set := EvidenceSet{Complete: tc.complete, Fragments: []EvidenceFragment{
				{ID: "e1", Source: "notice", LotID: "1", Text: tc.text},
				{ID: "e2", Source: "other lot", LotID: "2", Text: "НМЦ: 2 000 000 руб."},
				{ID: "e3", Source: "appendix", LotID: "1", Text: tc.other},
			}}
			finding := ModelFinding{
				Code: entities.QualificationNMC, LotID: "1", Verdict: entities.QualificationYes,
				Value: "999999", Currency: "RUB", Evidence: []ModelCitation{{ID: "e1", Quote: tc.text}},
			}
			for _, findings := range [][]ModelFinding{nil, {finding}} {
				got := ApplyFindings(facts, set, findings)
				require.Equal(t, tc.want, got.Conditions[nmcIndex].Verdict)
				require.Equal(t, tc.absent, got.PriceAbsent)
				require.Equal(t, tc.conflict, got.Conditions[nmcIndex].Conflict)
				if tc.absent || tc.want != entities.QualificationUnknown {
					require.NotEmpty(t, got.Conditions[nmcIndex].Evidence)
				}
			}
		})
	}
}

func TestDocumentOverridesCardPermissionWhenItConflicts(t *testing.T) {
	listed := "900000"
	card := entities.ProcurementCard{
		ProcurementSummary: entities.ProcurementSummary{InitialPrice: &listed},
		Currency:           "RUB",
		Properties:         map[string]string{"Состав заявки": "Только коммерческое предложение"},
	}
	set := EvidenceSet{Complete: true, Fragments: []EvidenceFragment{
		{Source: "notice", Text: "НМЦ: 1 200 000 руб."},
		{Source: "requirements", Text: "Заявка должна содержать декларацию о соответствии."},
	}}
	got := ApplyFindings(CheckCard(card, time.Time{}), set, nil)
	require.True(t, got.Conditions[nmcIndex].Conflict)
	require.Equal(t, entities.QualificationUnknown, got.Conditions[nmcIndex].Verdict)
	require.True(t, got.Conditions[submissionIndex].Conflict)
	require.Equal(t, entities.QualificationUnknown, got.Conditions[submissionIndex].Verdict)
}

func TestSubmissionRequiresAnAdditionalDocument(t *testing.T) {
	quote := "В составе заявки необходимо указать цену и срок поставки."
	set := EvidenceSet{Complete: true, Fragments: []EvidenceFragment{{ID: "e1", Text: quote}}}
	finding := ModelFinding{
		Code: entities.QualificationSubmission, Verdict: entities.QualificationNo, Stage: submissionStage,
		Evidence: []ModelCitation{{ID: "e1", Quote: quote}},
	}
	got := ApplyFindings(CheckCard(entities.ProcurementCard{}, time.Time{}), set, []ModelFinding{finding})
	require.Equal(t, entities.QualificationUnknown, got.Conditions[submissionIndex].Verdict)
}

func TestModelCitationVerifiesInlineNMC(t *testing.T) {
	const clause = "НМЦ: 1 000 000,01 руб., включая НДС."
	line := "В разделе 3 указана " + clause
	set := EvidenceSet{Complete: true, Fragments: []EvidenceFragment{{ID: "e1", Source: "notice", Text: line}}}
	facts := CheckCard(entities.ProcurementCard{}, time.Time{})
	finding := ModelFinding{
		Code: entities.QualificationNMC, Value: "999999", Verdict: entities.QualificationYes,
		Evidence: []ModelCitation{{ID: "e1", Quote: clause}},
	}
	require.Equal(t, entities.QualificationUnknown, ApplyFindings(facts, set, nil).Conditions[nmcIndex].Verdict)
	require.Equal(
		t,
		entities.QualificationNo,
		ApplyFindings(facts, set, []ModelFinding{finding}).Conditions[nmcIndex].Verdict,
	)

	listed := "900000"
	facts = CheckCard(entities.ProcurementCard{
		ProcurementSummary: entities.ProcurementSummary{InitialPrice: &listed}, Currency: "RUB",
	}, time.Time{})
	got := ApplyFindings(facts, set, nil)
	require.Equal(t, entities.QualificationUnknown, got.Conditions[nmcIndex].Verdict)
	require.True(t, got.Conditions[nmcIndex].Conflict)
}

func TestSubmissionListAndAlternatives(t *testing.T) {
	for _, text := range []string{
		"Заявка должна содержать:\n- декларацию о соответствии.",
		"Заявка должна содержать:\n- коммерческое предложение\n- декларацию о соответствии.",
		"В составе заявки необходимо представить следующие документы:\n- декларацию о соответствии.",
		"Заявка должна содержать декларацию или сертификат.",
	} {
		set := EvidenceSet{Complete: true, Fragments: []EvidenceFragment{{ID: "e1", Text: text}}}
		got := ApplyFindings(CheckCard(entities.ProcurementCard{}, time.Time{}), set, nil)
		require.Equal(t, entities.QualificationNo, got.Conditions[submissionIndex].Verdict)
	}
}

func TestEvidenceKeepsUnscopedLotAmbiguousAcrossFragments(t *testing.T) {
	var builder evidenceBuilder
	builder.result.Complete = true
	builder.add("notice", "v1", "", "Лот № 2\n"+strings.Repeat("Описание. ", 350)+
		"\nЗаявка должна содержать декларацию о соответствии.")
	require.Len(t, builder.result.Fragments, 3)
	require.False(t, builder.result.Complete)
	for _, f := range builder.result.Fragments {
		require.False(t, applicableFragment(f, "1"))
	}
}

func TestEvidenceDoesNotTreatSplitPriceAsCompleteAmount(t *testing.T) {
	var builder evidenceBuilder
	builder.result.Complete = true
	pricePrefix := "НМЦ: 1 000 000 руб."
	pad := strings.Repeat("x", fragmentMaxBytes-len(pricePrefix)-1)
	builder.add("notice", "v1", "", pad+"\n"+pricePrefix+" 01 коп.")
	require.Len(t, builder.result.Fragments, 2)
	require.True(t, builder.result.Fragments[0].endsMidLine)
	got := ApplyFindings(CheckCard(entities.ProcurementCard{}, time.Time{}), builder.result, nil)
	require.Equal(t, entities.QualificationUnknown, got.Conditions[nmcIndex].Verdict)
}

func TestConflictingSubmissionDocumentsKeepBothEvidenceSources(t *testing.T) {
	set := EvidenceSet{Complete: true, Fragments: []EvidenceFragment{
		{ID: "e1", Source: "notice.pdf", Text: "Для участия достаточно коммерческого предложения."},
		{ID: "e2", Source: "requirements.docx", Text: "Заявка должна содержать декларацию."},
	}}
	facts := ApplyFindings(CheckCard(entities.ProcurementCard{}, time.Time{}), set, nil)
	submission := facts.Conditions[submissionIndex]
	require.Equal(t, entities.QualificationUnknown, submission.Verdict)
	require.Equal(t, entities.QualificationConflictingEvidence, submission.ReasonCode)
	require.Len(t, submission.Evidence, 2)
}

func TestHistoricalPreliminaryRequiresDocumentedAbsence(t *testing.T) {
	admission := entities.QualificationAdmission{
		State: entities.QualificationReview, Selection: entities.QualificationPreliminary,
		Conditions: []entities.QualificationCheck{
			{Code: entities.QualificationSoftware, Verdict: entities.QualificationYes, Note: "Лицензия."},
			{Code: entities.QualificationNMC, Verdict: entities.QualificationUnknown, Note: "НМЦ не подтверждена."},
			{Code: entities.QualificationSubmission, Verdict: entities.QualificationYes, Note: "Достаточно КП."},
			{Code: entities.QualificationSMB, Verdict: entities.QualificationYes, Note: "Участие открыто."},
		},
	}
	require.Equal(t, entities.QualificationNone, CompleteAdmission(admission).Selection)
	admission.Conditions[nmcIndex].Note = unpublishedCardPriceNote
	admission.Conditions[nmcIndex].Evidence = []entities.QualificationEvidence{{Source: "НМЦ", Quote: "Не указана"}}
	require.Equal(t, entities.QualificationPreliminary, CompleteAdmission(admission).Selection)
}
