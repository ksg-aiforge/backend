package procurement

import (
	"testing"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/service/procurement/matching"
)

func TestMeasureMatchingQuality(t *testing.T) {
	rows := []EvaluationRow{
		{Number: "1", Generation: "g", Allowed: [][]int64{{12}}},
		{Number: "2", Generation: "g", Absent: true},
		{Number: "3", ForbiddenExact: []int64{12}},
	}
	result := MatchingResult{Generation: "g", Items: []MatchedItem{
		{
			Line: matching.Line{Number: "1"},
			Match: matching.LineMatch{
				State:      matchedRow,
				Candidates: []int64{12},
				Quote:      &matching.Quote{Components: []matching.Component{{ProductID: 12}}},
			},
		},
		{Line: matching.Line{Number: "2"}, Match: matching.LineMatch{State: noCatalogMatch}},
		{
			Line: matching.Line{Number: "3"},
			Match: matching.LineMatch{
				State: matchedRow,
				Quote: &matching.Quote{Components: []matching.Component{{ProductID: 12}}},
			},
		},
	}}
	m, err := MeasureMatching(rows, result)
	require.NoError(t, err)
	require.Equal(t, 1, m.PoolHits)
	require.Equal(t, 1, m.CorrectInPool)
	require.Equal(t, 1, m.Wrong)
	require.Equal(t, 2, m.Confirmed)
	require.Equal(t, 1, m.VerifiedAbsent)
}
