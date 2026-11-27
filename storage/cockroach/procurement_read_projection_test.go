package cockroach

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/service/procurement/matching"
)

func TestTenderMatchProjectionReportsVATOnlyForApplicableDraftComponents(t *testing.T) {
	for _, tc := range []struct {
		name        string
		hasVAT      *bool
		unfinished  bool
		wantReady   bool
		wantVATRisk bool
	}{
		{name: "unknown VAT", wantReady: true, wantVATRisk: true},
		{name: "without VAT", hasVAT: readBool(false), wantReady: true, wantVATRisk: true},
		{name: "confirmed VAT", hasVAT: readBool(true), wantReady: true},
		{name: "component outside a complete draft", hasVAT: readBool(false), unfinished: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			price := "120"
			rows := []tenderReadMatchRow{
				{Done: true, Output: readJSON(t, matching.RequirementSet{Complete: true})},
				{Unit: "row-1", Done: true, Output: readJSON(t, matching.LineMatch{
					State: "matched", Quote: &matching.Quote{Total: price, Components: []matching.Component{{
						SKU: "SKU-1", Name: "Product", Quantity: 1, Price: &price, Sum: price, HasVAT: tc.hasVAT,
					}},
					},
				})},
			}
			if tc.unfinished {
				rows = append(rows, tenderReadMatchRow{Unit: "row-2"})
			}

			projection, _, err := tenderMatchProjection(rows)
			require.NoError(t, err)
			require.Equal(t, tc.wantReady, projection.Ready)
			require.Equal(t, tc.wantVATRisk, projection.CatalogVATUnconfirmed)
		})
	}
}

func readJSON(t *testing.T, value any) json.RawMessage {
	t.Helper()
	data, err := json.Marshal(value)
	require.NoError(t, err)
	return data
}

func readBool(value bool) *bool { return &value }
