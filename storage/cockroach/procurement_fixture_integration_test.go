package cockroach

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/matching"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/qualification"
	"git.limits.run/ksg/ai_forge/backend/storage/meilisearch"
)

func TestReadFixturesAcceptanceData(t *testing.T) {
	store := procurementTestStore(t)
	ctx := t.Context()
	suffix := rand.Text()
	key := entities.ProcurementKey{
		Source:     "clickmarket",
		ExternalID: "0fixture-export-acceptance-" + suffix,
	}
	index := "fixture-index-" + suffix
	t.Cleanup(func() { cleanupFixtureAcceptanceData(t, store, key, index) })

	snapshotAt := time.Now().UTC().Truncate(time.Second)
	published := snapshotAt.Add(-time.Hour)
	deadline := snapshotAt.Add(24 * time.Hour)
	price := "900 000,00"
	card := entities.ProcurementCard{ProcurementSummary: entities.ProcurementSummary{
		Key: key, Number: "Q-42", URL: "https://example.test/q-42", Title: "Shared software procurement",
		Status: entities.ProcurementStatusOpen, PublishedAt: &published, Deadline: &deadline, InitialPrice: &price,
		CustomerName: "Acceptance customer",
	}}
	require.NoError(t, store.saveSummary(ctx, card.ProcurementSummary, time.Time{}))
	version, payload, err := encodeCard(card)
	require.NoError(t, err)
	_, err = store.saveCardVersion(ctx, key, card, version, payload)
	require.NoError(t, err)

	qualificationVersion, err := qualification.PipelineVersion(qualification.CascadeSettings{
		Common: qualification.NeuralSettings{Provider: "openrouter", Model: "fixture-model", Reasoning: "off"},
	})
	require.NoError(t, err)
	stages := map[string]matching.StageConfig{}
	for _, id := range []string{matching.ExtractStage, matching.QueryStage, matching.SelectStage} {
		stages[id] = matching.StageConfig{
			Model:     "fixture-model",
			Reasoning: "minimal",
			MaxTokens: 128,
		}
	}
	modelVersion, err := matching.PipelineVersion(stages)
	require.NoError(t, err)
	settings := entities.ProcurementFixtureSettings{
		QualificationVersion: qualificationVersion, Index: index,
		MatchingPipeline: matching.Digest(
			modelVersion,
			meilisearch.Config{Index: index}.SearchVersion(),
			"pricing-and-eligibility-v3",
		),
	}
	input, err := store.qualificationInput(ctx, key, settings.QualificationVersion)
	require.NoError(t, err)
	admission := entities.QualificationAdmission{
		State: entities.QualificationAdmitted, Selection: entities.QualificationFull,
		EvaluationState: entities.QualificationEvaluationCurrent, Reason: "All saved checks are confirmed.",
		Conditions: []entities.QualificationCheck{
			{
				Code:    entities.QualificationSoftware,
				Verdict: entities.QualificationYes,
				Note:    "Software.",
			},
			{
				Code:     entities.QualificationNMC,
				Verdict:  entities.QualificationYes,
				Note:     "Within limit.",
				Evidence: []entities.QualificationEvidence{{Source: "card", Quote: price}},
			},
			{
				Code:    entities.QualificationSubmission,
				Verdict: entities.QualificationYes,
				Note:    "Quote is enough.",
			},
			{
				Code:    entities.QualificationSMB,
				Verdict: entities.QualificationYes,
				Note:    "Open participation.",
			},
		},
	}
	encodedAdmission, err := json.Marshal([]entities.QualificationAdmission{admission})
	require.NoError(t, err)
	_, err = store.db.ExecContext(ctx, `
		INSERT INTO procurement_qualification(source, external_id, input_version, pipeline_version, admission)
		VALUES ($1, $2, $3, $4, $5::JSONB)
	`, key.Source, key.ExternalID, input.Version, settings.QualificationVersion, string(encodedAdmission))
	require.NoError(t, err)
	_, err = store.db.ExecContext(ctx, `
		UPDATE procurement SET analysis_pending=false WHERE (source,external_id)=($1,$2)
	`, key.Source, key.ExternalID)
	require.NoError(t, err)

	generation := "fixture-generation-v1"
	_, err = store.db.ExecContext(ctx, `
		UPSERT INTO catalog_search_index(name, attempt, lease_until, generation, document_count, completed_at)
		VALUES ($1, 'fixture', now(), $2, 1, now())
	`, settings.Index, generation)
	require.NoError(t, err)
	matchVersion := matching.Digest(
		input.Version,
		settings.QualificationVersion,
		generation,
		settings.MatchingPipeline,
	)
	matchScope := matching.Digest(
		settings.MatchingPipeline,
		settings.QualificationVersion,
		generation,
	)
	productID := nowProductID()
	_, err = store.db.ExecContext(ctx, `
		INSERT INTO catalog_products(product_id, vendor_slug, sku, name)
		VALUES ($1, 'kaspersky', 'SKU-42', 'Product 42')
	`, productID)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = store.db.ExecContext(
			context.Background(),
			"DELETE FROM catalog_products WHERE product_id = $1",
			productID,
		)
	})
	_, err = store.db.ExecContext(ctx, `
		INSERT INTO procurement_match(source, external_id, lot, version, scope) VALUES ($1, $2, '', $3, $4)
	`, key.Source, key.ExternalID, matchVersion, matchScope)
	require.NoError(t, err)
	root, err := json.Marshal(matching.RequirementSet{Complete: true})
	require.NoError(t, err)
	line, err := json.Marshal(
		matching.Line{
			Raw: "Two licenses",
			Facts: []matching.Fact{
				{Field: "order_qty", Value: "2"},
				{Field: "order_unit", Value: "pcs"},
			},
		},
	)
	require.NoError(t, err)
	componentPrice := "120.50"
	matched, err := json.Marshal(
		matching.LineMatch{
			State: "matched",
			Quote: &matching.Quote{
				Total: "241.00",
				Components: []matching.Component{
					{
						ProductID: productID,
						SKU:       "SKU-42",
						Name:      "Product 42",
						Quantity:  2,
						Price:     &componentPrice,
						Sum:       "241.00",
					},
				},
			},
		},
	)
	require.NoError(t, err)
	_, err = store.db.ExecContext(ctx, `
		INSERT INTO procurement_match_work(source, external_id, lot, unit, input, output, done)
		VALUES ($1, $2, '', '', '{}', $3::JSONB, true), ($1, $2, '', 'row-1', $4::JSONB, $5::JSONB, true)
	`, key.Source, key.ExternalID, string(root), string(line), string(matched))
	require.NoError(t, err)

	records, err := store.ReadFixtures(ctx, settings, snapshotAt, 50)
	require.NoError(t, err)
	record := findFixtureRecord(records, key)
	require.Equal(t, admission, record.Admission)
	require.Len(t, record.MatchRows, 2)
	require.Equal(t, []string{tenderListVendorKaspersky}, record.Vendors)

	limited, err := store.ReadFixtures(ctx, settings, snapshotAt, 1)
	require.NoError(t, err)
	require.Len(t, limited, 1)
	require.Equal(t, key, limited[0].Input.Key)

	withoutIndex := settings
	withoutIndex.Index = "fixture-index-not-built"
	noMatch, err := store.ReadFixtures(ctx, withoutIndex, snapshotAt, 50)
	require.NoError(t, err)
	require.Empty(t, findFixtureRecord(noMatch, key).MatchRows)

	_, err = store.db.ExecContext(ctx, `
		UPDATE procurement SET analysis_pending=true WHERE (source,external_id)=($1,$2)
	`, key.Source, key.ExternalID)
	require.NoError(t, err)
	pending, err := store.ReadFixtures(ctx, settings, snapshotAt, 50)
	require.NoError(t, err)
	for _, record := range pending {
		require.NotEqual(t, key, record.Input.Key, "CLI must not export the previous verdict after an input event")
	}
	_, err = store.db.ExecContext(ctx, `
		UPDATE procurement SET qualification_summary=qualification_summary - 'read'
		WHERE (source,external_id)=($1,$2)
	`, key.Source, key.ExternalID)
	require.NoError(t, err)
	processed, remaining, err := store.ReconcileLegacyTenderAnalysis(ctx, settings.QualificationVersion, 1)
	require.NoError(t, err)
	require.Equal(t, 1, processed)
	require.False(t, remaining)
	requireAnalysisPending(t, store, key, boolPointer(true))
	var snapshotReady bool
	require.NoError(t, store.db.GetContext(ctx, &snapshotReady, `
		SELECT qualification_summary->'read' IS NOT NULL AND
			qualification_summary->'read' ? 'techSpecLots' FROM procurement
		WHERE (source,external_id)=($1,$2)
	`, key.Source, key.ExternalID))
	require.True(t, snapshotReady)

	_, err = store.db.ExecContext(ctx, `
		UPDATE procurement SET analysis_pending=NULL WHERE (source,external_id)=($1,$2)
	`, key.Source, key.ExternalID)
	require.NoError(t, err)
	_, err = store.ReadFixtures(ctx, settings, snapshotAt, 50)
	require.ErrorContains(t, err, "tender analysis reconciliation is incomplete")
	processed, remaining, err = store.ReconcileLegacyTenderAnalysis(ctx, settings.QualificationVersion, 1)
	require.NoError(t, err)
	require.Equal(t, 1, processed)
	require.False(t, remaining)
	restored, err := store.ReadFixtures(ctx, settings, snapshotAt, 50)
	require.NoError(t, err)
	require.Equal(t, admission, findFixtureRecord(restored, key).Admission)
}

func findFixtureRecord(
	records []entities.ProcurementFixtureRecord,
	key entities.ProcurementKey,
) entities.ProcurementFixtureRecord {

	for _, record := range records {
		if record.Input.Key == key {
			return record
		}
	}
	return entities.ProcurementFixtureRecord{}
}

func cleanupFixtureAcceptanceData(
	t *testing.T,
	store *Storage,
	key entities.ProcurementKey,
	index string,
) {

	t.Helper()
	ctx := context.Background()
	for _, table := range []string{"procurement_match", "procurement_qualification", "procurement_card_version", "procurement_work"} {
		_, err := store.db.ExecContext(
			ctx,
			"DELETE FROM "+table+" WHERE source = $1 AND external_id = $2",
			key.Source,
			key.ExternalID,
		)
		require.NoError(t, err)
	}
	_, err := store.db.ExecContext(
		ctx,
		"DELETE FROM procurement WHERE source = $1 AND external_id = $2",
		key.Source,
		key.ExternalID,
	)
	require.NoError(t, err)
	_, err = store.db.ExecContext(ctx, "DELETE FROM catalog_search_index WHERE name = $1", index)
	require.NoError(t, err)
}
