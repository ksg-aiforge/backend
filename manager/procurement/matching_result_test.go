package procurement

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/matching"
)

func TestPartialMatchingDraft(t *testing.T) {
	b := func(v any) json.RawMessage { out, err := json.Marshal(v); require.NoError(t, err); return out }
	root := matching.RequirementSet{
		Complete: true,
		LotFacts: []matching.Fact{
			{
				Field:     partialBid,
				Qualifier: permissionAllowed,
				Evidence:  []matching.Evidence{{ID: "f", Quote: "по позициям"}},
			},
		},
	}
	price := "12.34"
	rows := []entities.MatchState{
		{Done: true, Output: b(root)},
		{
			Unit:  "1",
			Done:  true,
			Input: b(matching.Line{Ref: "r1", Number: "3", Raw: "Suite"}),
			Output: b(
				matching.LineMatch{
					State: matchedRow,
					Quote: &matching.Quote{
						Total: price,
						Components: []matching.Component{
							{Name: "Suite", SKU: "SKU", Quantity: 1, Price: &price, Sum: price},
						},
					},
				},
			),
		},
		{
			Unit:   "2",
			Done:   true,
			Input:  b(matching.Line{Ref: "r2"}),
			Output: b(matching.LineMatch{State: noCatalogMatch}),
		},
	}
	got, err := assembleMatch(rows, &price)
	require.NoError(t, err)
	require.NotNil(t, got.QuoteDraft)
	require.Equal(t, price, got.QuoteDraft.Total.String())
	require.Equal(t, "3", got.QuoteDraft.Lines[0].Number)
	got, err = assembleMatch(rows, nil)
	require.NoError(t, err)
	require.NotNil(t, got.QuoteDraft)
	require.True(t, got.QuoteDraft.NMCUnconfirmed)
	require.True(t, got.QuoteDraft.RequiresApproval)
	less := "12.33"
	got, err = assembleMatch(rows, &less)
	require.NoError(t, err)
	require.Nil(t, got.QuoteDraft)
	root.LotFacts = nil
	rows[0].Output = b(root)
	got, err = assembleMatch(rows, &price)
	require.NoError(t, err)
	require.Nil(t, got.QuoteDraft)
	require.Len(t, got.Items, 2)
}

func TestPermanentAndTransientMatchingErrors(t *testing.T) {
	code, retry := failureDisposition(&matching.StageError{Code: "store_unavailable", Retry: true}, 3)
	require.Equal(t, "store_unavailable", code)
	require.False(t, retry)
	_, retry = failureDisposition(&matching.StageError{Code: "model_rpc_Unauthenticated"}, 1)
	require.False(t, retry)
	_, retry = failureDisposition(&matching.StageError{Code: "model_rpc_Unavailable", Retry: true}, 6)
	require.True(t, retry)
}

func TestDraftLineCarriesManualCheckNote(t *testing.T) {
	b := func(v any) json.RawMessage { out, err := json.Marshal(v); require.NoError(t, err); return out }
	price := "100.00"
	rows := []entities.MatchState{
		{Done: true, Output: b(matching.RequirementSet{Complete: true})},
		{
			Unit: "1", Done: true,
			Input: b(matching.Line{Ref: "r1", Number: "1", Raw: "Suite"}),
			Output: b(matching.LineMatch{
				State: matchedRow, ManualCheck: true,
				Note: "Условия заказчика не проверены по каталогу, требуется ручная проверка: Рег.номер ПО: 205",
				Quote: &matching.Quote{
					Total: price,
					Components: []matching.Component{
						{Name: "Suite", SKU: "SKU", Quantity: 1, Price: &price, Sum: price},
					},
				},
			}),
		},
	}
	got, err := assembleMatch(rows, &price)
	require.NoError(t, err)
	require.NotNil(t, got.QuoteDraft)
	require.True(t, got.QuoteDraft.Lines[0].ManualCheck)
	require.Contains(t, got.QuoteDraft.Lines[0].Note, "Рег.номер ПО: 205")
	require.Contains(t, got.Reasons, "Есть условия заказчика, не проверенные по каталогу")
}
