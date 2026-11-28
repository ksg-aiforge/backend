package procurement

import (
	"log/slog"
	"testing"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/qualification"
)

func TestMarkerAttrsNameTheSignAndThePlaceWithoutLotText(t *testing.T) {
	set := qualification.EvidenceSet{Complete: true, Fragments: []qualification.EvidenceFragment{{
		ID: "e1", Source: "card.lots.items", LotID: "1", Text: "Офисный пакет\nMicrosoft Office 2021"}}}
	finding := qualification.ModelFinding{
		Code: entities.QualificationSoftware, Verdict: entities.QualificationNo, LotID: "1",
		Origin:   qualification.OriginSubjectFirst,
		Evidence: []qualification.ModelCitation{{ID: "e1", Quote: "Офисный пакет"}},
	}
	rejected := qualification.SubjectNoQuoteRejection(finding, set)
	require.Equal(t, "marker", rejected)
	attrs := markerAttrs(rejected, finding, set)
	require.Len(t, attrs, 2)
	require.Equal(t, slog.String("marker_kind", "desc_strong_latin"), attrs[0])
	require.Equal(t, slog.String("marker_context", "position"), attrs[1])
	require.Nil(t, markerAttrs("nomatch", finding, set))
}
