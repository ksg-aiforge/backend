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
		LotID: "second", Stage: "submission", Evidence: []ModelCitation{{ID: "e1", Quote: quote}}}
	require.Equal(t, entities.QualificationUnknown, ApplyFindings(facts, evidence, []ModelFinding{finding}).Conditions[2].Verdict)
	evidence.Fragments[0].LotID = "second"
	require.Equal(t, entities.QualificationYes, ApplyFindings(facts, evidence, []ModelFinding{finding}).Conditions[2].Verdict)
	evidence.Complete = false
	require.Equal(t, entities.QualificationUnknown, ApplyFindings(facts, evidence, []ModelFinding{finding}).Conditions[2].Verdict)
}
