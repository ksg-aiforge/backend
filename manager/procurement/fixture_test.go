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

func (s *fixtureStore) ReadFixtures(_ context.Context, _ entities.ProcurementFixtureSettings, _ time.Time, _ int) ([]entities.ProcurementFixtureRecord, error) {
	s.called = true
	return s.records, nil
}

func TestFixtureExporterUsesSavedAdmissionAndLot(t *testing.T) {
	snapshotAt := time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)
	deadline := snapshotAt.Add(24 * time.Hour)
	price := "900000"
	store := &fixtureStore{records: []FixtureRecord{{
		Input: entities.QualificationInput{Card: entities.ProcurementCard{ProcurementSummary: entities.ProcurementSummary{
			Key: entities.ProcurementKey{Source: "clickmarket", ExternalID: "42"}, Number: "42", URL: "https://example.test/42",
			Title: "Licenses", CustomerName: "Customer", PublishedAt: &snapshotAt, Deadline: &deadline, InitialPrice: &price,
		}}},
		Admission: entities.QualificationAdmission{
			LotID: "lot-1", State: entities.QualificationAdmitted, Reason: "Saved verdict",
			EvaluationState: entities.QualificationEvaluationCurrent, Selection: entities.QualificationFull,
			Conditions: []entities.QualificationCheck{
				{Code: entities.QualificationSoftware, Verdict: entities.QualificationYes, Note: "Software"},
				{Code: entities.QualificationNMC, Verdict: entities.QualificationYes, Note: "NMC", Evidence: []entities.QualificationEvidence{{Source: "card", Quote: "900000"}}},
			},
		},
		MatchRows: []entities.MatchState{
			{Done: true, Output: marshalFixture(t, matching.RequirementSet{Complete: true})},
			{Unit: "1", Done: true, Input: marshalFixture(t, matching.Line{Raw: "License", Facts: []matching.Fact{{Field: "order_qty", Value: "2"}, {Field: "order_unit", Value: "pcs"}}}), Output: marshalFixture(t, matching.LineMatch{State: "matched", Quote: &matching.Quote{Total: "240", Components: []matching.Component{{SKU: "SKU-1", Name: "License", Quantity: 2, Price: stringPtr("120"), Sum: "240"}}}})},
		},
	}}}

	exporter := NewFixtureExporter(store, entities.ProcurementFixtureSettings{})
	got, err := exporter.Export(t.Context(), snapshotAt, 50)

	require.NoError(t, err)
	require.True(t, store.called)
	require.Len(t, got.Items, 1)
	item := got.Items[0]
	require.Equal(t, base64.RawURLEncoding.EncodeToString([]byte("clickmarket\x1f42\x1flot-1")), item.ID)
	require.Equal(t, "click", item.Listings[0].Source)
	require.Equal(t, "admitted", item.Admission.State)
	require.Equal(t, "Saved verdict", item.Admission.Reason)
	require.Equal(t, "current", item.Admission.EvaluationState)
	require.Equal(t, "lot-1", *item.LotNumber)
	require.Equal(t, "draft", item.QuotePrep)
	require.Len(t, item.QuoteDraft.Lines, 1)
	require.Equal(t, "SKU-1", item.Items[0].CatalogMatch.SKU)
}

func marshalFixture(t *testing.T, value any) json.RawMessage {
	t.Helper()
	data, err := json.Marshal(value)
	require.NoError(t, err)
	return data
}

func stringPtr(value string) *string { return &value }
