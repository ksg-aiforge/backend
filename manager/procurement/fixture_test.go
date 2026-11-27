package procurement

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/matching"
)

type fixtureStore struct {
	called  bool
	records []FixtureRecord
}

func (s *fixtureStore) RunInReadTx(ctx context.Context, fn func(context.Context) error) error {
	return fn(ctx)
}

func (s *fixtureStore) ReadFixtures(
	_ context.Context,
	_ entities.ProcurementFixtureSettings,
	_ time.Time,
	_ int,
) ([]entities.ProcurementFixtureRecord, error) {

	s.called = true
	return s.records, nil
}

func TestFixtureExporterUsesSavedAdmissionAndLot(t *testing.T) {
	snapshotAt := time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)
	deadline := snapshotAt.Add(24 * time.Hour)
	price := "900000"
	store := &fixtureStore{records: []FixtureRecord{{
		Input: entities.QualificationInput{
			Card: entities.ProcurementCard{ProcurementSummary: entities.ProcurementSummary{
				Key: entities.ProcurementKey{
					Source:     "clickmarket",
					ExternalID: "42",
				},
				Number:       "42",
				URL:          "https://example.test/42",
				Title:        "Licenses",
				CustomerName: "Customer",
				PublishedAt:  &snapshotAt,
				Deadline:     &deadline,
				InitialPrice: &price,
			}},
		},
		Admission: entities.QualificationAdmission{
			LotID: "lot-1", State: entities.QualificationAdmitted, Reason: "Saved verdict",
			EvaluationState: entities.QualificationEvaluationCurrent, Selection: entities.QualificationFull,
			Conditions: []entities.QualificationCheck{
				{
					Code:    entities.QualificationSoftware,
					Verdict: entities.QualificationYes,
					Note:    "Software",
				},
				{
					Code:     entities.QualificationNMC,
					Verdict:  entities.QualificationYes,
					Note:     "NMC",
					Evidence: []entities.QualificationEvidence{{Source: "card", Quote: "900000"}},
				},
			},
		},
		MatchRows: []entities.MatchState{
			{Done: true, Output: marshalFixture(t, matching.RequirementSet{Complete: true})},
			{
				Unit: "1",
				Done: true,
				Input: marshalFixture(
					t,
					matching.Line{
						Raw: "License",
						Facts: []matching.Fact{
							{Field: "order_qty", Value: "2"},
							{Field: "order_unit", Value: "pcs"},
						},
					},
				),
				Output: marshalFixture(
					t,
					matching.LineMatch{
						State: "matched",
						Quote: &matching.Quote{
							Total: "240",
							Components: []matching.Component{
								{
									SKU:      "SKU-1",
									Name:     "License",
									Quantity: 2,
									Price:    stringPtr("120"),
									Sum:      "240",
								},
							},
						},
					},
				),
			},
		},
	}}}

	exporter := NewFixtureExporter(store, entities.ProcurementFixtureSettings{})
	got, err := exporter.Export(t.Context(), snapshotAt, 50)

	require.NoError(t, err)
	require.True(t, store.called)
	require.Len(t, got.Items, 1)
	item := got.Items[0]
	require.Equal(
		t,
		base64.RawURLEncoding.EncodeToString([]byte("clickmarket\x1f42\x1flot-1")),
		item.ID,
	)
	require.Equal(t, "click", item.Listings[0].Source)
	require.Equal(t, "admitted", item.Admission.State)
	require.Equal(t, "Saved verdict", item.Admission.Reason)
	require.Equal(t, "current", item.Admission.EvaluationState)
	require.Equal(t, "lot-1", *item.LotNumber)
	require.Equal(t, "draft", item.QuotePrep)
	require.Len(t, item.QuoteDraft.Lines, 1)
	require.Equal(t, "SKU-1", item.Items[0].CatalogMatch.SKU)
}

func TestFixtureExporterMatchesReadAnalysisAndSystemProposal(t *testing.T) {
	snapshotAt := time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)
	deadline := snapshotAt.Add(4 * time.Hour)
	price := "900000"
	hasVAT := false
	store := &fixtureStore{records: []FixtureRecord{{
		Input: entities.QualificationInput{
			Card: entities.ProcurementCard{ProcurementSummary: entities.ProcurementSummary{
				Key:    entities.ProcurementKey{Source: "tektorg", ExternalID: "parity"},
				Number: "parity", Title: "Parity", CustomerName: "Customer", PublishedAt: &snapshotAt,
				Deadline: &deadline, InitialPrice: &price,
			}, Currency: "RUB", AttachmentsComplete: true,
				Properties: map[string]string{"Формат договора": "Работа по счету без договора"}},
		},
		Admission: entities.QualificationAdmission{
			State: entities.QualificationAdmitted, Reason: "Saved verdict",
			EvaluationState: entities.QualificationEvaluationCurrent,
			Conditions: []entities.QualificationCheck{
				{Code: entities.QualificationSoftware, Verdict: entities.QualificationYes},
				{Code: entities.QualificationNMC, Verdict: entities.QualificationYes},
				{Code: entities.QualificationSubmission, Verdict: entities.QualificationYes},
				{Code: entities.QualificationSMB, Verdict: entities.QualificationYes},
			},
		},
		Vendors: []string{"kaspersky"},
		MatchRows: []entities.MatchState{
			{Done: true, Output: marshalFixture(t, matching.RequirementSet{Complete: true, LotFacts: []matching.Fact{
				{Field: "payment", Value: "Предоплата 5 дней"},
				{Field: "delivery", Value: "10 дней"},
				{Field: "quote_validity", Value: "30 дней"},
			}})},
			{
				Unit: "row-1", Done: true,
				Input: marshalFixture(t, matching.Line{Ref: "source-row-1", Raw: "License", Facts: []matching.Fact{
					{Field: "order_qty", Value: "1"}, {Field: "order_unit", Value: "шт."},
				}}),
				Output: marshalFixture(t, matching.LineMatch{State: "matched", Quote: &matching.Quote{
					Total: "120", Components: []matching.Component{{
						SKU: "SKU-1", Name: "License", Quantity: 1, Price: stringPtr("120"), Sum: "120",
						HasVAT: &hasVAT,
					}},
				}}),
			},
		},
	}}}

	got, err := NewFixtureExporter(store, entities.ProcurementFixtureSettings{}).Export(t.Context(), snapshotAt, 50)
	require.NoError(t, err)
	require.Len(t, got.Items, 1)

	data, err := json.Marshal(got.Items[0])
	require.NoError(t, err)
	var view struct {
		Payment struct {
			Kind  string  `json:"kind"`
			Days  *int    `json:"days"`
			Basis *string `json:"basis"`
		} `json:"payment"`
		ContractFormat        string   `json:"contractFormat"`
		HasTechSpec           *bool    `json:"hasTechSpec"`
		OfferValidityDays     *int     `json:"offerValidityDays"`
		RequiredDeliveryDays  *int     `json:"requiredDeliveryDays"`
		CatalogVATUnconfirmed bool     `json:"catalogVatUnconfirmed"`
		Vendors               []string `json:"vendors"`
		QuoteDraft            struct {
			Lines []struct {
				SourceRow string `json:"sourceRow"`
				SKU       string `json:"sku"`
			} `json:"lines"`
		} `json:"quoteDraft"`
	}
	require.NoError(t, json.Unmarshal(data, &view))
	require.Equal(t, "prepay", view.Payment.Kind)
	require.Equal(t, intPtr(5), view.Payment.Days)
	require.Equal(t, stringPtr("Предоплата 5 дней"), view.Payment.Basis)
	require.Equal(t, "by_invoice", view.ContractFormat)
	require.Equal(t, boolPtr(false), view.HasTechSpec)
	require.Equal(t, intPtr(30), view.OfferValidityDays)
	require.Equal(t, intPtr(10), view.RequiredDeliveryDays)
	require.True(t, view.CatalogVATUnconfirmed)
	require.Equal(t, []string{"kaspersky"}, view.Vendors)
	require.Equal(t, "source-row-1", view.QuoteDraft.Lines[0].SourceRow)
	require.Equal(t, "SKU-1", view.QuoteDraft.Lines[0].SKU)
}

func TestFixtureTenderScopesLotAndKeepsUnverifiedNMC(t *testing.T) {
	now := time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)
	deadline := now.Add(time.Hour)
	firstPrice, secondPrice := "100", "200,50"
	firstQty, secondQty := "1", "2"
	card := entities.ProcurementCard{ProcurementSummary: entities.ProcurementSummary{
		Key: entities.ProcurementKey{
			Source:     "tektorg",
			ExternalID: "two-lots",
		}, Number: "two-lots", Title: "Common title",
		PublishedAt: &now, Deadline: &deadline,
	}, Currency: "RUB", Lots: []entities.ProcurementLot{
		{
			ID:        "first",
			Subject:   "First lot",
			Price:     &firstPrice,
			Customers: []entities.ProcurementParty{{Name: "First customer"}},
			Items:     []entities.ProcurementItem{{Name: "First item", Quantity: &firstQty}},
		},
		{
			ID:        "second",
			Subject:   "Second lot",
			Price:     &secondPrice,
			Customers: []entities.ProcurementParty{{Name: "Second customer"}},
			Items:     []entities.ProcurementItem{{Name: "Second item", Quantity: &secondQty}},
		},
	}}
	got, err := fixtureTender(
		FixtureRecord{
			Input: entities.QualificationInput{Card: card},
			Admission: entities.QualificationAdmission{
				LotID: "second", State: entities.QualificationReview, Reason: "Price awaits confirmation",
				Conditions: []entities.QualificationCheck{
					{Code: entities.QualificationNMC, Verdict: entities.QualificationUnknown},
				},
			},
		}, now,
	)

	require.NoError(t, err)
	require.Equal(t, "Second lot", got.Title)
	require.Equal(t, "Second customer", got.Customer.Name)
	require.Equal(t, "unverified", got.NMC.State)
	require.InDelta(t, 200.5, *got.NMC.AmountRub, 0.001)
	require.Equal(t, []FixtureItem{{Name: "Second item", Qty: 2}}, got.Items)
}

func TestFixtureNMCDoesNotLabelUnknownCurrencyAsRubles(t *testing.T) {
	price := "100"
	card := entities.ProcurementCard{Price: &price, Currency: "USD"}
	got := fixtureNMC(card, entities.QualificationAdmission{})
	require.Equal(t, FixtureNMC{State: "absent", VAT: "unknown"}, got)
}

func TestFixtureCustomerPrefersListedCustomerOverOrganizer(t *testing.T) {
	got := fixtureCustomer(entities.ProcurementCard{
		ProcurementSummary: entities.ProcurementSummary{CustomerName: "Listed customer"},
		Organizer:          entities.ProcurementParty{Name: "Organizer"},
	}, "")
	require.Equal(t, "Listed customer", got.Name)
}

func marshalFixture(t *testing.T, value any) json.RawMessage {
	t.Helper()
	data, err := json.Marshal(value)
	require.NoError(t, err)
	return data
}

func stringPtr(value string) *string { return &value }
