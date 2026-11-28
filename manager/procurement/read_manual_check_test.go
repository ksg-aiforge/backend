package procurement

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSystemProposalCarriesTheManualCheckNote(t *testing.T) {
	note := "Условия заказчика не проверены по каталогу, требуется ручная проверка: Рег.номер ПО: 205"
	result := MatchingResult{QuoteDraft: &QuoteDraft{Lines: []DraftLine{
		{SourceRow: "r1", SKU: "SKU-1", Name: "Checked", Qty: 1, Price: json.Number("100"), Sum: json.Number("100")},
		{
			SourceRow:   "r2",
			SKU:         "SKU-2",
			Name:        "Needs a look",
			Qty:         2,
			Price:       json.Number("50"),
			Sum:         json.Number("100"),
			ManualCheck: true,
			Note:        note,
		},
	}}}
	proposal, err := tenderProposal("t1", TenderPayment{}, result)
	require.NoError(t, err)
	require.Len(t, proposal.System.Rows, 2)
	require.False(t, proposal.System.Rows[0].ManualCheck)
	require.Nil(t, proposal.System.Rows[0].ManualCheckNote)
	require.True(t, proposal.System.Rows[1].ManualCheck)
	require.NotNil(t, proposal.System.Rows[1].ManualCheckNote)
	require.Equal(t, note, *proposal.System.Rows[1].ManualCheckNote)
}

func TestManualCheckWithoutTextStillGetsANote(t *testing.T) {
	result := MatchingResult{QuoteDraft: &QuoteDraft{Lines: []DraftLine{
		{
			SourceRow:   "r1",
			SKU:         "S",
			Name:        "N",
			Qty:         1,
			Price:       json.Number("10"),
			Sum:         json.Number("10"),
			ManualCheck: true,
		},
	}}}
	proposal, err := tenderProposal("t1", TenderPayment{}, result)
	require.NoError(t, err)
	row := proposal.System.Rows[0]
	require.True(t, row.ManualCheck)
	require.NotNil(t, row.ManualCheckNote)
	require.NotEmpty(t, *row.ManualCheckNote, "the client must never receive an empty note for a marked row")
}

func TestSystemProposalKeepsManualCheckForEachBundleComponent(t *testing.T) {
	lines := []DraftLine{
		{SourceRow: "r1", SKU: "BASE", Price: json.Number("100"), ManualCheck: true},
		{SourceRow: "r1", SKU: "ADD", Price: json.Number("20"), ManualCheck: true},
		{SourceRow: "r2", SKU: "SINGLE", Price: json.Number("5")},
	}
	project := func(lines []DraftLine) []TenderProposalRow {
		proposal, err := tenderProposal("t1", TenderPayment{}, MatchingResult{QuoteDraft: &QuoteDraft{Lines: lines}})
		require.NoError(t, err)
		return proposal.System.Rows
	}
	rows := project(lines)
	require.Len(t, rows, 3)
	require.Equal(t, "r1", rows[0].ID)
	require.Equal(t, "r2", rows[2].ID)
	require.NotEqual(t, rows[0].ID, rows[1].ID)
	require.True(t, rows[0].ManualCheck)
	require.True(t, rows[1].ManualCheck)
	require.NotNil(t, rows[0].ManualCheckNote)
	require.NotNil(t, rows[1].ManualCheckNote)

	lines[1].Price = json.Number("30")
	rowsAgain := project(append([]DraftLine{{SourceRow: "r3", SKU: "OTHER", Price: json.Number("10")}}, lines...))
	require.Equal(t, rows[1].ID, rowsAgain[2].ID)
}

func TestBundleComponentIDDoesNotReplaceALegacyID(t *testing.T) {
	result := MatchingResult{QuoteDraft: &QuoteDraft{Lines: []DraftLine{
		{SourceRow: "r1", SKU: "BASE", Price: json.Number("1")},
		{SourceRow: "r1", SKU: "EXTRA", productID: 5, Price: json.Number("1")},
		{SourceRow: "r1:component:product:5", SKU: "OTHER", Price: json.Number("1")},
		{SKU: "LEGACY", Price: json.Number("1")},
	}}}
	proposal, err := tenderProposal("t1", TenderPayment{}, result)
	require.NoError(t, err)
	require.Len(t, proposal.System.Rows, 4)
	require.Equal(t, "r1", proposal.System.Rows[0].ID)
	require.NotEqual(t, "r1:component:product:5", proposal.System.Rows[1].ID)
	require.Equal(t, "r1:component:product:5", proposal.System.Rows[2].ID)
	require.Equal(t, "t1-3", proposal.System.Rows[3].ID)
}
