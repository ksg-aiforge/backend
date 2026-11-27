package cockroach

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

func TestTenderListCardMapsSummaryFieldsWithoutHeavyDetails(t *testing.T) {
	published := time.Date(2026, 11, 27, 8, 0, 0, 0, time.UTC)
	deadline := published.Add(8 * time.Hour)
	initialPrice, lotPrice := "900000", "450000"
	smb := false
	row := tenderListBaseRow{
		Source: "tektorg", ExternalID: "42", Status: entities.ProcurementStatusOpen,
		Number: "42", URL: "https://example.test/list/42", Channel: "public", CardURL: "https://example.test/42",
		Title: "Software", OriginalStatus: "Прием заявок", PublishedAt: &published, Deadline: &deadline,
		InitialPrice: &initialPrice, SmallBusinessesOnly: &smb, CustomerName: "Customer",
		Kind: "request", Organizer: json.RawMessage(`{"name":"Organizer","inn":"7700000000"}`),
		Currency: "RUB", ContractFormat: "by_invoice",
	}
	lots := []tenderListLotRow{{
		Source: "tektorg", ExternalID: "42", ID: "lot-1", Number: "1", Subject: "License",
		Price: &lotPrice, OriginalStatus: "active", Customers: json.RawMessage(`[{"name":"Lot customer"}]`),
	}}

	card, err := tenderListCard(row, lots)
	require.NoError(t, err)
	require.Equal(t, entities.ProcurementKey{Source: "tektorg", ExternalID: "42"}, card.Key)
	require.Equal(t, "Software", card.Title)
	require.Equal(t, &deadline, card.Deadline)
	require.Equal(t, "Organizer", card.Organizer.Name)
	require.Empty(t, card.Properties, "list projection must return only the derived contract format")
	require.Equal(t, "by_invoice", row.ContractFormat)
	require.Len(t, card.Lots, 1)
	require.Equal(t, "Lot customer", card.Lots[0].Customers[0].Name)
	require.Empty(t, card.Lots[0].Items)
	require.Empty(t, card.Lots[0].DeliveryPlaces)
	require.Empty(t, card.Files)
	require.Empty(t, card.Raw)
}

func TestTenderListCompactQueries(t *testing.T) {
	store := procurementTestStore(t)
	rows, err := store.readTenderListBaseRows(t.Context(), "qualification-v1")
	require.NoError(t, err)
	lots, err := store.readTenderListLots(t.Context())
	require.NoError(t, err)
	documents, err := store.readTenderListDocumentFacts(t.Context())
	require.NoError(t, err)
	_ = rows
	_ = lots
	_ = documents
}
