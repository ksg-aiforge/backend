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
