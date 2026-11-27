package matching

import (
	"github.com/stretchr/testify/require"
	"testing"
)

func TestExtractionRejectsForeignCitation(t *testing.T) {
	src := []Source{{ID: "s", Anchor: "a", Text: "Subscription on 12 devices", Role: "data"}}
	ext := Extraction{Rows: []Line{{Ref: "s#1", Anchor: "a", Raw: "Subscription on 12 devices", Sources: []string{"s"}}}, Facts: []Fact{{Target: "s#1", Field: "coverage", Value: "12 devices", Qualifier: "exact", Action: "stated", Evidence: []Evidence{{ID: "other", Quote: "12 devices"}}}}}
	require.Error(t, validateExtraction(src, ext))
	ext.Facts[0].Evidence[0].ID = "s"
	require.NoError(t, validateExtraction(src, ext))
}
func TestAmendmentReplacesOnlyNamedLine(t *testing.T) {
	root := RequirementSet{Complete: true, Lines: []Line{{Ref: "s#1", Number: "3", Facts: []Fact{{Field: "order_qty", Value: "50"}, {Field: "term", Value: "12 months"}}}}}
	applyFacts(&root, []Fact{{Target: "number:3", Field: "order_qty", Value: "75", Action: "amended"}}, nil)
	require.Equal(t, "75", root.Lines[0].Value("order_qty"))
	require.Equal(t, "12 months", root.Lines[0].Value("term"))
}
