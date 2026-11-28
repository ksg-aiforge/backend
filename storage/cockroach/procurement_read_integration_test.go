package cockroach

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/matching"
	"git.limits.run/ksg/ai_forge/backend/storage"
)

func TestReadTenderProceduresProjectsCurrentCardQualificationAndPending(t *testing.T) {
	store := procurementTestStore(t)
	ctx := t.Context()
	source := "read-api-" + rand.Text()
	qualificationVersion := "qualification-v1"
	matchingPipeline := "matching-v1"
	index := "read-index-" + rand.Text()
	generation := "generation-v1"
	productID := nowProductID()
	now := time.Now().UTC().Truncate(time.Microsecond)
	deadline := now.Add(time.Hour)
	t.Cleanup(func() { cleanupTenderReadData(t, store, source) })

	savedVersion := insertTenderReadProcedure(t, store, source, "saved", deadline, qualificationVersion, true)
	insertTenderReadProcedure(t, store, source, "pending", deadline, qualificationVersion, false)
	_, err := store.db.ExecContext(ctx, `
		INSERT INTO catalog_products(product_id, vendor_slug, sku, name) VALUES ($1, 'kaspersky', 'SKU-1', 'Product')
	`, productID)
	require.NoError(t, err)
	_, err = store.db.ExecContext(ctx, `
		INSERT INTO catalog_search_index(name, attempt, lease_until, generation, document_count, completed_at)
		VALUES ($1, 'read-test', now(), $2, 1, now())
	`, index, generation)
	require.NoError(t, err)
	matchVersion := matching.Digest(savedVersion, qualificationVersion, generation, matchingPipeline)
	matchScope := matching.Digest(matchingPipeline, qualificationVersion, generation)
	_, err = store.db.ExecContext(ctx, `
		INSERT INTO procurement_match(source, external_id, lot, version, scope) VALUES ($1, 'saved', '', $2, $3)
	`, source, matchVersion, matchScope)
	require.NoError(t, err)
	matchOutput, err := json.Marshal(map[string]any{
		"quote": map[string]any{"components": []map[string]any{{"productId": productID}}},
	})
	require.NoError(t, err)
	_, err = store.db.ExecContext(ctx, `
		INSERT INTO procurement_match_work(source, external_id, lot, unit, input, output, done)
		VALUES ($1, 'saved', '', 'row-1', '{}'::JSONB, $2::JSONB, true)
	`, source, string(matchOutput))
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = store.db.ExecContext(
			context.Background(),
			"DELETE FROM catalog_products WHERE product_id = $1",
			productID,
		)
		_, _ = store.db.ExecContext(context.Background(), "DELETE FROM catalog_search_index WHERE name = $1", index)
	})
	_, err = store.db.ExecContext(ctx, `
		UPSERT INTO procurement_source_state(source, first_completed, completed_through)
		VALUES ($1, true, $2)
	`, source, now)
	require.NoError(t, err)
	_, err = store.db.ExecContext(ctx, `
		UPDATE procurement_work SET retry_at = NULL, last_error = 'http_503'
		WHERE source = $1 AND external_id = 'pending' AND stage = 'card' AND file_key = ''
	`, source)
	require.NoError(t, err)

	settings := entities.ProcurementFixtureSettings{
		QualificationVersion: qualificationVersion,
		Index:                index,
		MatchingPipeline:     matchingPipeline,
	}
	procedures, err := store.ReadTenderProcedures(ctx, settings, now)
	require.NoError(t, err)
	selected := make(map[string]entities.ProcurementReadProcedure)
	for _, procedure := range procedures {
		if procedure.Key.Source == source {
			selected[procedure.Key.ExternalID] = procedure
		}
	}
	require.Len(t, selected, 2)
	require.Equal(t, "saved", selected["saved"].Card.Number)
	require.Equal(t, savedVersion, selected["saved"].InputVersion)
	require.Equal(t, qualificationVersion, selected["saved"].QualificationVersion)
	require.Len(t, selected["saved"].Admissions, 1)
	require.False(t, selected["saved"].QualificationPending)
	require.Equal(t, []string{tenderListVendorKaspersky}, selected["saved"].Vendors[""])
	require.True(t, selected["pending"].QualificationPending)
	require.Empty(t, selected["pending"].Admissions)
	require.True(t, selected["pending"].CardUnavailable)

	compact, err := store.ReadTenderListProcedures(ctx, settings, now)
	require.NoError(t, err)
	compactByID := make(map[string]entities.ProcurementReadProcedure)
	for _, procedure := range compact {
		if procedure.Key.Source == source {
			compactByID[procedure.Key.ExternalID] = procedure
		}
	}
	require.Equal(t, selected["saved"].Card.Number, compactByID["saved"].Card.Number)
	require.Equal(t, selected["saved"].Card.Title, compactByID["saved"].Card.Title)
	require.Equal(t, selected["saved"].Admissions, compactByID["saved"].Admissions)
	require.Equal(t, selected["saved"].InputVersion, compactByID["saved"].InputVersion)
	require.Equal(t, selected["saved"].Vendors, compactByID["saved"].Vendors)
	require.Equal(t, selected["saved"].Match, compactByID["saved"].Match)
	require.True(t, compactByID["pending"].QualificationPending)
	pendingCard := selected["pending"].Card
	pendingCard.Lots = []entities.ProcurementLot{{ID: "lot-a"}, {ID: "lot-b"}}
	pendingCard.Properties = map[string]string{" Порядок подачи предложений ": " По отдельным лотам "}
	pendingVersion, pendingPayload, err := encodeCard(pendingCard)
	require.NoError(t, err)
	_, err = store.saveCardVersion(ctx, pendingCard.Key, pendingCard, pendingVersion, pendingPayload)
	require.NoError(t, err)
	compact, err = store.ReadTenderListProcedures(ctx, settings, now)
	require.NoError(t, err)
	for _, procedure := range compact {
		if procedure.Key == selected["pending"].Key {
			require.True(t, procedure.SeparateLots)
			require.Len(t, procedure.Card.Lots, 2)
			require.Equal(t, "lot-a", procedure.Card.Lots[0].ID)
			require.Equal(t, "lot-b", procedure.Card.Lots[1].ID)
		}
	}
	_, err = store.db.ExecContext(ctx, `
		UPDATE procurement SET analysis_pending=NULL WHERE source=$1 AND external_id='saved'
	`, source)
	require.NoError(t, err)
	legacy, err := store.ReadTenderListProcedures(ctx, settings, now)
	require.NoError(t, err)
	for _, procedure := range legacy {
		if procedure.Key == selected["saved"].Key {
			require.True(t, procedure.QualificationPending)
			require.Empty(t, procedure.Admissions, "pending units come from the compact current card")
		}
	}
	_, err = store.db.ExecContext(ctx, `
		UPDATE procurement SET analysis_pending=false WHERE source=$1 AND external_id='saved'
	`, source)
	require.NoError(t, err)

	one, found, err := store.ReadTenderProcedure(
		ctx,
		entities.ProcurementKey{Source: source, ExternalID: "saved"},
		settings,
		now,
	)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, selected["saved"].Admissions, one.Admissions)

	states, err := store.ReadTenderSourceStates(ctx)
	require.NoError(t, err)
	var state entities.ProcurementSourceReadState
	for _, candidate := range states {
		if candidate.Source == source {
			state = candidate
		}
	}
	require.WithinDuration(t, now, state.UpdatedAt, time.Microsecond)
	require.Empty(t, state.Error, "card and attachment work must not set list health")

	_, err = store.db.ExecContext(ctx, `
		UPDATE procurement_qualification SET input_version = 'stale-version'
		WHERE source = $1 AND external_id = 'saved'
	`, source)
	require.NoError(t, err)
	stale, found, err := store.ReadTenderProcedure(
		ctx,
		entities.ProcurementKey{Source: source, ExternalID: "saved"},
		settings,
		now,
	)
	require.NoError(t, err)
	require.True(t, found)
	require.True(t, stale.QualificationPending)
	require.Empty(t, stale.InputVersion)
	require.Len(t, stale.Admissions, 1, "the last saved verdict remains available while the current input is pending")
}

func TestReadTenderProcedureTreatsChangedDocumentVersionAsPending(t *testing.T) {
	store := procurementTestStore(t)
	ctx := t.Context()
	source := "read-api-doc-" + rand.Text()
	externalID := "document-change"
	qualificationVersion := "qualification-v1"
	now := time.Now().UTC().Truncate(time.Microsecond)
	deadline := now.Add(time.Hour)
	t.Cleanup(func() { cleanupTenderReadData(t, store, source) })
	insertTenderReadProcedure(t, store, source, externalID, deadline, qualificationVersion, false)

	file := entities.ProcurementFile{
		Name: "terms.pdf", URL: "https://example.test/terms.pdf?document=expected",
	}
	key := entities.ProcurementKey{Source: source, ExternalID: externalID}
	card := entities.ProcurementCard{ProcurementSummary: entities.ProcurementSummary{
		Key: key, Number: externalID, URL: "https://example.test/" + externalID, Title: "Document change",
		Status: entities.ProcurementStatusOpen, Deadline: &deadline, CustomerName: "Customer",
	}, Files: []entities.ProcurementFile{file}, AttachmentsComplete: true}
	version, payload, err := encodeCard(card)
	require.NoError(t, err)
	_, err = store.saveCardVersion(ctx, key, card, version, payload)
	require.NoError(t, err)
	fileKey := fingerprint([]byte(procurementFileID(file)))
	require.NoError(t, store.saveFile(ctx, key, fileKey, file, false))
	unexpected, err := json.Marshal(entities.ProcurementFile{
		Name: "ТЗ from unrelated active row.pdf", URL: "https://example.test/terms.pdf?document=extra",
	})
	require.NoError(t, err)
	_, err = store.db.ExecContext(ctx, `
		INSERT INTO procurement_file(source,external_id,file_key,file,active)
		VALUES ($1,$2,'unexpected',$3::JSONB,true)
	`, source, externalID, string(unexpected))
	require.NoError(t, err)
	input, err := store.qualificationInput(ctx, key, qualificationVersion)
	require.NoError(t, err)
	admissions, err := json.Marshal([]entities.QualificationAdmission{{
		State: entities.QualificationAdmitted, Reason: "saved",
		EvaluationState: entities.QualificationEvaluationCurrent,
	}})
	require.NoError(t, err)
	_, err = store.db.ExecContext(ctx, `
		INSERT INTO procurement_qualification(source, external_id, input_version, pipeline_version, admission)
		VALUES ($1, $2, $3, $4, $5::JSONB)
	`, source, externalID, input.Version, qualificationVersion, string(admissions))
	require.NoError(t, err)
	_, err = store.db.ExecContext(ctx, `
		UPDATE procurement SET analysis_pending=false WHERE source=$1 AND external_id=$2
	`, source, externalID)
	require.NoError(t, err)
	settings := entities.ProcurementFixtureSettings{QualificationVersion: qualificationVersion}
	current, found, err := store.ReadTenderProcedure(ctx, key, settings, now)
	require.NoError(t, err)
	require.True(t, found)
	require.False(t, current.QualificationPending)
	access, found, err := store.ReadTenderFileAccess(ctx, key, settings)
	require.NoError(t, err)
	require.True(t, found)
	require.False(t, access.QualificationPending)
	require.Equal(t, current.Admissions, access.Admissions)
	require.Equal(t, current.InputVersion, access.InputVersion)
	require.Empty(t, access.Facts)
	_, err = store.db.ExecContext(ctx, `
		UPDATE procurement SET qualification_summary = qualification_summary #- ARRAY['read','techSpecLots']
		WHERE (source,external_id)=($1,$2)
	`, source, externalID)
	require.NoError(t, err)
	compact, err := store.ReadTenderListProcedures(ctx, settings, now)
	require.NoError(t, err)
	for _, procedure := range compact {
		if procedure.Key == key {
			require.Equal(t, current.Facts[""].HasTechSpec, procedure.Facts[""].HasTechSpec)
		}
	}
	storedFile := file
	storedFile.Name = "ТЗ from stored metadata.pdf"
	storedMetadata, err := json.Marshal(storedFile)
	require.NoError(t, err)
	_, err = store.db.ExecContext(ctx, `
		UPDATE procurement_file SET file=$4::JSONB
		WHERE (source,external_id,file_key)=($1,$2,$3)
	`, source, externalID, fileKey, string(storedMetadata))
	require.NoError(t, err)
	input, err = store.qualificationInput(ctx, key, qualificationVersion)
	require.NoError(t, err)
	_, err = store.db.ExecContext(ctx, `
		UPDATE procurement_qualification SET input_version=$3
		WHERE (source,external_id)=($1,$2)
	`, source, externalID, input.Version)
	require.NoError(t, err)
	storedName, found, err := store.ReadTenderProcedure(ctx, key, settings, now)
	require.NoError(t, err)
	require.True(t, found)
	compact, err = store.ReadTenderListProcedures(ctx, settings, now)
	require.NoError(t, err)
	for _, procedure := range compact {
		if procedure.Key == key {
			require.Equal(t, boolPointer(true), storedName.Facts[""].HasTechSpec)
			require.Equal(t, storedName.Facts[""].HasTechSpec, procedure.Facts[""].HasTechSpec)
		}
	}
	file.Name = "ТЗ terms.pdf"
	card.Files[0] = file
	techVersion, techPayload, err := encodeCard(card)
	require.NoError(t, err)
	_, err = store.saveCardVersion(ctx, key, card, techVersion, techPayload)
	require.NoError(t, err)
	require.NoError(t, store.saveFile(ctx, key, fileKey, file, true))
	withTechSpec, found, err := store.ReadTenderProcedure(ctx, key, settings, now)
	require.NoError(t, err)
	require.True(t, found)
	compact, err = store.ReadTenderListProcedures(ctx, settings, now)
	require.NoError(t, err)
	for _, procedure := range compact {
		if procedure.Key == key {
			require.Equal(t, boolPointer(true), withTechSpec.Facts[""].HasTechSpec)
			require.Equal(t, withTechSpec.Facts[""].HasTechSpec, procedure.Facts[""].HasTechSpec)
		}
	}

	object, err := json.Marshal(entities.ProcurementObject{
		Key: "sha256/ready", SHA256: "ready", MediaType: "application/pdf", Size: 10,
	})
	require.NoError(t, err)
	_, err = store.db.ExecContext(ctx, `
		INSERT INTO procurement_file_version(source, external_id, file_key, hash, object)
		VALUES ($1, $2, $3, 'ready', $4::JSONB)
	`, source, externalID, fileKey, string(object))
	require.NoError(t, err)
	_, err = store.db.ExecContext(ctx, `
		UPDATE procurement_file SET content_hash = 'ready'
		WHERE source = $1 AND external_id = $2 AND file_key = $3
	`, source, externalID, fileKey)
	require.NoError(t, err)
	_, err = store.db.ExecContext(ctx, `
		DELETE FROM procurement_work
		WHERE source = $1 AND external_id = $2 AND stage = 'attachment' AND file_key = $3
	`, source, externalID, fileKey)
	require.NoError(t, err)
	changed, found, err := store.ReadTenderProcedure(ctx, key, settings, now)
	require.NoError(t, err)
	require.True(t, found)
	require.True(t, changed.QualificationPending)
	require.Empty(t, changed.InputVersion)
	require.Equal(t, boolPointer(true), changed.Facts[""].HasTechSpec)
	compact, err = store.ReadTenderListProcedures(ctx, settings, now)
	require.NoError(t, err)
	for _, procedure := range compact {
		if procedure.Key == key {
			require.Equal(t, changed.Facts[""].HasTechSpec, procedure.Facts[""].HasTechSpec)
		}
	}
}

func TestReadTenderProcedureRepairsAttachmentMetadataAcrossRetries(t *testing.T) {
	store := procurementTestStore(t)
	ctx := t.Context()
	source := "read-api-attachment-" + rand.Text()
	externalID := "attachment-repair"
	qualificationVersion := "qualification-attachment-v1"
	now := time.Now().UTC().Truncate(time.Microsecond)
	deadline := now.Add(time.Hour)
	t.Cleanup(func() { cleanupTenderReadData(t, store, source) })
	insertTenderReadProcedure(t, store, source, externalID, deadline, qualificationVersion, false)

	file := entities.ProcurementFile{ID: "terms", Name: "Terms", URL: "https://example.test/terms.pdf"}
	key := entities.ProcurementKey{Source: source, ExternalID: externalID}
	card := entities.ProcurementCard{ProcurementSummary: entities.ProcurementSummary{
		Key: key, Number: externalID, URL: "https://example.test/" + externalID, Title: "Attachment repair",
		Status: entities.ProcurementStatusOpen, Deadline: &deadline, CustomerName: "Customer",
	}, Files: []entities.ProcurementFile{file}, AttachmentsComplete: true}
	version, payload, err := encodeCard(card)
	require.NoError(t, err)
	_, err = store.saveCardVersion(ctx, key, card, version, payload)
	require.NoError(t, err)
	fileKey := fingerprint([]byte(procurementFileID(file)))
	require.NoError(t, store.saveFile(ctx, key, fileKey, file, false))
	input, err := store.qualificationInput(ctx, key, qualificationVersion)
	require.NoError(t, err)
	admissions, err := json.Marshal([]entities.QualificationAdmission{{
		State: entities.QualificationAdmitted, Reason: "saved",
		EvaluationState: entities.QualificationEvaluationCurrent,
	}})
	require.NoError(t, err)
	_, err = store.db.ExecContext(ctx, `
		INSERT INTO procurement_qualification(source, external_id, input_version, pipeline_version, admission)
		VALUES ($1, $2, $3, $4, $5::JSONB)
	`, source, externalID, input.Version, qualificationVersion, string(admissions))
	require.NoError(t, err)
	_, err = store.db.ExecContext(ctx, `
		UPDATE procurement SET analysis_pending=false WHERE (source,external_id)=($1,$2)
	`, source, externalID)
	require.NoError(t, err)
	settings := entities.ProcurementFixtureSettings{QualificationVersion: qualificationVersion}

	object, err := json.Marshal(entities.ProcurementObject{
		Key: "sha256/ready", SHA256: "ready", MediaType: "application/pdf", Size: 10,
	})
	require.NoError(t, err)
	_, err = store.db.ExecContext(ctx, `
		INSERT INTO procurement_file_version(source, external_id, file_key, hash, object)
		VALUES ($1, $2, $3, 'ready', $4::JSONB)
	`, source, externalID, fileKey, string(object))
	require.NoError(t, err)
	_, err = store.db.ExecContext(ctx, `
		UPDATE procurement_file SET content_hash='ready'
		WHERE (source,external_id,file_key)=($1,$2,$3)
	`, source, externalID, fileKey)
	require.NoError(t, err)
	_, err = store.db.ExecContext(ctx, `
		DELETE FROM procurement_work
		WHERE (source,external_id,stage,file_key)=($1,$2,'attachment',$3)
	`, source, externalID, fileKey)
	require.NoError(t, err)

	changed, found, err := store.ReadTenderProcedure(ctx, key, settings, now)
	require.NoError(t, err)
	require.True(t, found)
	require.True(t, changed.QualificationPending)
	require.Empty(t, changed.InputVersion)
	require.Nil(t, changed.Facts[""].HasTechSpec)
	require.Equal(t, "Terms.pdf", changed.Card.Files[0].Name)

	currentInput, err := store.qualificationInput(ctx, key, qualificationVersion)
	require.NoError(t, err)
	require.Equal(t, "Terms", currentInput.Documents[0].File.Name)
	_, err = store.db.ExecContext(ctx, `
		UPDATE procurement_qualification SET input_version=$3 WHERE (source,external_id)=($1,$2)
	`, source, externalID, currentInput.Version)
	require.NoError(t, err)
	require.NoError(t, store.enqueueWork(ctx, key, entities.ProcurementStageAttachment, fileKey, false))
	claims, err := store.ClaimProcurementWork(ctx, entities.ProcurementStageAttachment, 1, []string{source}, source)
	require.NoError(t, err)
	require.Len(t, claims, 1)
	attachment := entities.ProcurementAttachment{Object: &entities.ProcurementObject{
		Key: "sha256/ready", SHA256: "ready", Size: 10, DownloadName: "Confirmed.pdf",
	}}
	stale := claims[0]
	stale.Token = "stale-token"
	require.ErrorIs(t, store.SaveProcurementAttachment(ctx, stale, attachment), storage.ErrStaleLease)
	attempts := 0
	require.NoError(t, store.RunInTx(ctx, func(txCtx context.Context) error {
		attempts++
		if saveErr := store.SaveProcurementAttachment(txCtx, claims[0], attachment); saveErr != nil {
			return saveErr
		}
		if attempts == 1 {
			return &pgconn.PgError{Code: "40001", Message: "retry attachment transaction"}
		}
		return nil
	}))
	require.Equal(t, 2, attempts)

	repaired, err := store.qualificationInput(ctx, key, qualificationVersion)
	require.NoError(t, err)
	require.Equal(t, currentInput.Version, repaired.Version)
	require.Equal(t, "Terms", repaired.Documents[0].File.Name)
	require.Equal(t, "Confirmed.pdf", repaired.Documents[0].Object.DownloadName)
	require.Equal(t, "application/pdf", repaired.Documents[0].Object.MediaType)
	projection, found, err := store.ReadTenderProcedure(ctx, key, settings, now)
	require.NoError(t, err)
	require.True(t, found)
	require.False(t, projection.QualificationPending)
	require.Equal(t, "Confirmed.pdf", projection.Card.Files[0].Name)
}

func TestTenderListSnapshotTracksPartialExtraTechSpec(t *testing.T) {
	store := procurementTestStore(t)
	ctx := t.Context()
	source := "read-api-partial-tech-" + rand.Text()
	externalID := "partial-tech"
	key := entities.ProcurementKey{Source: source, ExternalID: externalID}
	deadline := time.Now().Add(time.Hour)
	t.Cleanup(func() { cleanupTenderReadData(t, store, source) })
	insertTenderReadProcedure(t, store, source, externalID, deadline, "qualification-v1", false)

	card := entities.ProcurementCard{ProcurementSummary: entities.ProcurementSummary{
		Key: key, Number: externalID, Title: "Partial documents", Status: entities.ProcurementStatusOpen,
		Deadline: &deadline,
	}, Partial: true}
	version, payload, err := encodeCard(card)
	require.NoError(t, err)
	_, err = store.saveCardVersion(ctx, key, card, version, payload)
	require.NoError(t, err)
	extra := entities.ProcurementFile{Name: "ТЗ extra.pdf", URL: "https://example.test/extra.pdf"}
	fileKey := fingerprint([]byte(procurementFileID(extra)))
	require.NoError(t, store.saveFile(ctx, key, fileKey, extra, false))
	require.NoError(t, store.reconcileTenderAnalysis(ctx, key))

	var lots []string
	var raw []byte
	require.NoError(t, store.db.GetContext(ctx, &raw, `
		SELECT qualification_summary->'read'->'techSpecLots' FROM procurement
		WHERE (source,external_id)=($1,$2)
	`, source, externalID))
	require.NoError(t, json.Unmarshal(raw, &lots))
	require.Equal(t, []string{""}, lots)

	extra.Name = "General terms.pdf"
	require.NoError(t, store.saveFile(ctx, key, fileKey, extra, false))
	require.NoError(t, store.reconcileTenderAnalysis(ctx, key))
	require.NoError(t, store.db.GetContext(ctx, &raw, `
		SELECT qualification_summary->'read'->'techSpecLots' FROM procurement
		WHERE (source,external_id)=($1,$2)
	`, source, externalID))
	require.NoError(t, json.Unmarshal(raw, &lots))
	require.Empty(t, lots)
	_, err = store.db.ExecContext(ctx, `
		UPDATE procurement SET qualification_summary = qualification_summary #- ARRAY['read','techSpecLots']
		WHERE (source,external_id)=($1,$2)
	`, source, externalID)
	require.NoError(t, err)
	processed, remaining, err := store.ReconcileLegacyTenderAnalysis(ctx, "qualification-v1", 1)
	require.NoError(t, err)
	require.Zero(t, processed, "optional list facts must not block API startup")
	require.False(t, remaining)
	_, err = store.db.ExecContext(ctx, `
		UPDATE procurement_qualification_cursor SET source=$1,external_id='' WHERE singleton
	`, source)
	require.NoError(t, err)
	require.NoError(t, store.ScheduleQualification(ctx, "qualification-v1", 1))
	var ready bool
	require.NoError(t, store.db.GetContext(ctx, &ready, `
		SELECT qualification_summary->'read' ? 'techSpecLots' FROM procurement
		WHERE (source,external_id)=($1,$2)
	`, source, externalID))
	require.True(t, ready, "the regular qualification cursor fills optional list facts")
}

func TestTenderListProjectionKeepsHiddenRowsAsLastSeenStubs(t *testing.T) {
	store := procurementTestStore(t)
	ctx := t.Context()
	source := "read-api-hidden-" + rand.Text()
	deadline := time.Now().Add(time.Hour)
	qualificationVersion := "qualification-v1"
	t.Cleanup(func() { cleanupTenderReadData(t, store, source) })

	for _, id := range []string{"excluded", "mixed", "evaluation-pending"} {
		insertTenderReadProcedure(t, store, source, id, deadline, qualificationVersion, true)
	}
	_, err := store.db.ExecContext(ctx, `
		UPDATE procurement_qualification SET admission=$3::JSONB
		WHERE (source,external_id)=($1,$2)
	`, source, "excluded", `[{"state":"excluded","evaluationState":"current"}]`)
	require.NoError(t, err)
	_, err = store.db.ExecContext(ctx, `
		UPDATE procurement_qualification SET admission=$3::JSONB
		WHERE (source,external_id)=($1,$2)
	`, source, "mixed", `[{"state":"excluded"},{"state":"admitted"}]`)
	require.NoError(t, err)
	_, err = store.db.ExecContext(ctx, `
		UPDATE procurement_qualification SET admission=$3::JSONB
		WHERE (source,external_id)=($1,$2)
	`, source, "evaluation-pending", `[{"state":"excluded","evaluationState":"pending"}]`)
	require.NoError(t, err)
	lastSeen := time.Now().Add(time.Minute).UTC().Truncate(time.Microsecond)
	_, err = store.db.ExecContext(ctx, `
		UPDATE procurement SET last_seen=$3 WHERE (source,external_id)=($1,$2)
	`, source, "excluded", lastSeen)
	require.NoError(t, err)
	noDeadline := entities.ProcurementCard{ProcurementSummary: entities.ProcurementSummary{
		Key:    entities.ProcurementKey{Source: source, ExternalID: "no-deadline"},
		Number: "no-deadline", Status: entities.ProcurementStatusOpen,
	}}
	noDeadlinePayload, err := json.Marshal(noDeadline)
	require.NoError(t, err)
	_, err = store.db.ExecContext(ctx, `
		INSERT INTO procurement(source,external_id,number,summary,status,last_seen,analysis_pending)
		VALUES ($1,$2,$2,$3::JSONB,'open',now(),true)
	`, source, "no-deadline", string(noDeadlinePayload))
	require.NoError(t, err)

	procedures, err := store.ReadTenderListProcedures(
		ctx, entities.ProcurementFixtureSettings{QualificationVersion: qualificationVersion}, time.Now(),
	)
	require.NoError(t, err)
	selected := make(map[string]entities.ProcurementReadProcedure)
	for _, procedure := range procedures {
		if procedure.Key.Source == source {
			selected[procedure.Key.ExternalID] = procedure
		}
	}
	require.Len(t, selected, 4)
	require.Empty(t, selected["excluded"].Card)
	require.True(t, lastSeen.Equal(selected["excluded"].LastSeen))
	require.Empty(t, selected["no-deadline"].Card)
	require.Equal(t, entities.ProcurementStatusOpen, selected["mixed"].Card.Status)
	require.Len(t, selected["mixed"].Admissions, 2)
	require.Equal(t, entities.ProcurementStatusOpen, selected["evaluation-pending"].Card.Status)
	require.Len(t, selected["evaluation-pending"].Admissions, 1)
}

func nowProductID() int64 {
	return time.Now().UnixNano() & 0x3fffffffffffffff
}

func insertTenderReadProcedure(
	t *testing.T,
	store *Storage,
	source string,
	externalID string,
	deadline time.Time,
	qualificationVersion string,
	withAdmission bool,
) string {

	t.Helper()
	ctx := t.Context()
	published := deadline.Add(-time.Hour)
	card := entities.ProcurementCard{ProcurementSummary: entities.ProcurementSummary{
		Key: entities.ProcurementKey{Source: source, ExternalID: externalID}, Number: externalID,
		URL: "https://example.test/" + externalID, Title: "Title " + externalID,
		Status: entities.ProcurementStatusOpen, PublishedAt: &published, Deadline: &deadline,
		CustomerName: "Customer",
	}}
	payload, err := json.Marshal(card)
	require.NoError(t, err)
	_, err = store.db.ExecContext(ctx, `
		INSERT INTO procurement(source, external_id, number, summary, status, last_seen, analysis_pending)
		VALUES ($1, $2, $2, $3::JSONB, 'open', $4, true)
	`, source, externalID, string(payload), published)
	require.NoError(t, err)
	_, err = store.db.ExecContext(ctx, `
		INSERT INTO procurement_work(source, external_id, stage, file_key, retry_at)
		VALUES ($1, $2, 'card', '', now())
	`, source, externalID)
	require.NoError(t, err)
	if !withAdmission {
		return ""
	}
	input, err := store.qualificationInput(
		ctx,
		entities.ProcurementKey{Source: source, ExternalID: externalID},
		qualificationVersion,
	)
	require.NoError(t, err)
	admissions, err := json.Marshal([]entities.QualificationAdmission{{
		State: entities.QualificationAdmitted, Reason: "saved",
		EvaluationState: entities.QualificationEvaluationCurrent,
	}})
	require.NoError(t, err)
	_, err = store.db.ExecContext(ctx, `
		INSERT INTO procurement_qualification(source, external_id, input_version, pipeline_version, admission)
		VALUES ($1, $2, $3, $4, $5::JSONB)
	`, source, externalID, input.Version, qualificationVersion, string(admissions))
	require.NoError(t, err)
	_, err = store.db.ExecContext(ctx, `
		UPDATE procurement SET analysis_pending=false WHERE source=$1 AND external_id=$2
	`, source, externalID)
	require.NoError(t, err)
	return input.Version
}

func cleanupTenderReadData(t *testing.T, store *Storage, source string) {
	t.Helper()
	for _, table := range []string{
		"procurement_match", "procurement_qualification", "procurement_file_version", "procurement_file",
		"procurement_card_version", "procurement_work",
		"procurement", "procurement_source_state",
	} {
		_, err := store.db.ExecContext(context.Background(), "DELETE FROM "+table+" WHERE source = $1", source)
		require.NoError(t, err)
	}
}

func TestTenderDownloadNameUsesTrustedRoseltorgPathForLegacyObject(t *testing.T) {
	for _, tc := range []struct {
		name, url, want string
	}{
		{
			name: "Roseltorg public route",
			url:  "https://com.roseltorg.ru/file/get/t/LotDocuments/id/4594566/name/contract.docx",
			want: "Проект договора.docx",
		},
		{name: "untrusted URL", url: "https://example.test/download/contract.docx", want: "Проект договора"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := entities.ProcurementFile{ID: "contract", URL: tc.url, Name: "Проект договора"}
			files := []entities.ProcurementFile{file}
			applyTenderDownloadNames(files, []entities.QualificationDocument{{
				File: file, State: "ready", Object: &entities.ProcurementObject{MediaType: "application/octet-stream"},
			}})
			require.Equal(t, tc.want, files[0].Name)
			require.Equal(t, tc.url, files[0].URL)
		})
	}
}
