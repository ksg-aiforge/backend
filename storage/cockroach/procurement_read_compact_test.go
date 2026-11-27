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
		Currency: "RUB", Properties: json.RawMessage(`{"contract":"by invoice"}`),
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
	require.Equal(t, "by invoice", card.Properties["contract"])
	require.Len(t, card.Lots, 1)
	require.Equal(t, "Lot customer", card.Lots[0].Customers[0].Name)
	require.Empty(t, card.Lots[0].Items)
	require.Empty(t, card.Lots[0].DeliveryPlaces)
	require.Empty(t, card.Files)
	require.Empty(t, card.Raw)
}

func TestTenderListDocumentsMapOnlyQualificationIdentity(t *testing.T) {
	documents := tenderListQualificationDocuments([]tenderListDocument{{
		Source: "tektorg", ExternalID: "42", ID: "terms", LotID: "lot-1", Name: "Terms.pdf",
		URL: "https://example.test/terms.pdf?X-Amz-Signature=secret", Version: "sha256", State: "ready",
	}})

	require.Equal(t, []entities.QualificationDocument{{
		File: entities.ProcurementFile{
			ID: "terms", LotID: "lot-1", Name: "Terms.pdf",
			URL: "https://example.test/terms.pdf?X-Amz-Signature=secret",
		},
		State: "ready",
	}}, documents)
	require.Nil(t, documents[0].Object, "list projection must not fetch attachment object details")
}
