package cockroach

import (
	"context"
	"crypto/rand"
	"database/sql"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/storage"
)

func TestQualificationLeaseAndStaleResult(t *testing.T) {
	db := procurementTestStore(t)
	ctx := t.Context()
	source := "qualification-" + rand.Text()
	version := "v1-" + rand.Text()
	key := entities.ProcurementKey{Source: source, ExternalID: "1"}
	_, err := db.db.ExecContext(ctx, `
		INSERT INTO procurement (source, external_id, number, summary, status)
		VALUES ($1, $2, '1', '{"status":"open","title":"Лицензия ПО"}'::JSONB, 'open')
	`, key.Source, key.ExternalID)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.db.ExecContext(context.Background(), "DELETE FROM procurement WHERE source=$1 AND external_id=$2",
			key.Source, key.ExternalID)
	})

	require.NoError(t, db.RunInTx(ctx, func(txCtx context.Context) error {
		input, loadErr := db.qualificationInput(txCtx, key, version)
		if loadErr != nil {
			return loadErr
		}
		return db.scheduleQualificationInput(txCtx, input)
	}))
	waiting, err := db.ClaimQualification(ctx, version)
	require.NoError(t, err)
	require.Nil(t, waiting, "a procurement without a full card must not occupy a worker")
	card := entities.ProcurementCard{ProcurementSummary: entities.ProcurementSummary{
		Key: key, Number: "1", Status: entities.ProcurementStatusOpen,
	}}
	cardVersion, payload, err := encodeCard(card)
	require.NoError(t, err)
	_, err = db.saveCardVersion(ctx, key, card, cardVersion, payload)
	require.NoError(t, err)
	require.NoError(t, db.RunInTx(ctx, func(txCtx context.Context) error {
		input, loadErr := db.qualificationInput(txCtx, key, version)
		if loadErr != nil {
			return loadErr
		}
		return db.scheduleQualificationInput(txCtx, input)
	}))
	var claims [2]*entities.QualificationInput
	var errs [2]error
	var group sync.WaitGroup
	for i := range claims {
		group.Go(func() { claims[i], errs[i] = db.ClaimQualification(ctx, version) })
	}
	group.Wait()
	require.NoError(t, errs[0])
	require.NoError(t, errs[1])
	input := claims[0]
	if input == nil {
		input = claims[1]
	} else {
		require.Nil(t, claims[1])
	}
	require.NotNil(t, input)
	require.Equal(t, key, input.Key)

	saved := []entities.QualificationAdmission{
		{LotID: "lot-1", State: entities.QualificationAdmitted, Selection: entities.QualificationFull},
		{
			LotID: "lot-2", State: entities.QualificationReview, Selection: entities.QualificationNone,
			EvaluationState: entities.QualificationEvaluationCurrent,
			Reason:          "Опубликованные сведения о НМЦ расходятся.",
			Conditions: []entities.QualificationCheck{
				{
					Code: entities.QualificationSoftware, Verdict: entities.QualificationYes,
					Note: "В извещении указана лицензия.",
				},
				{
					Code: entities.QualificationNMC, Verdict: entities.QualificationUnknown,
					ReasonCode: entities.QualificationConflictingEvidence,
					Note:       "Опубликованные сведения о НМЦ расходятся.",
					Evidence: []entities.QualificationEvidence{
						{
							Source:  "notice.docx",
							FileID:  "file-2",
							Version: "version-2",
							LotID:   "lot-2",
							Quote:   "НМЦ: 900 000 руб.",
						},
					},
				},
				{Code: entities.QualificationSubmission, Verdict: entities.QualificationYes, Note: "Достаточно КП."},
				{Code: entities.QualificationSMB, Verdict: entities.QualificationYes, Note: "Участие открыто."},
			},
		},
	}
	require.NoError(t, db.SaveQualification(ctx, *input, saved, nil))
	requireAnalysisPending(t, db, key, boolPointer(false))
	_, current, err := db.ReadQualification(ctx, key, version)
	require.NoError(t, err)
	require.Equal(t, saved, current)
	_, current, err = db.ReadQualification(ctx, key, version+"-new")
	require.NoError(t, err)
	require.Empty(t, current)

	_, err = db.db.ExecContext(ctx, "UPDATE procurement SET status='closed' WHERE source=$1 AND external_id=$2",
		key.Source, key.ExternalID)
	require.NoError(t, err)
	require.ErrorIs(t, db.SaveQualification(ctx, *input, saved, nil), storage.ErrStaleQualification)
	_, current, err = db.ReadQualification(ctx, key, version)
	require.NoError(t, err)
	require.Empty(t, current)
}

func TestQualificationInvalidatedWhileCardRefreshes(t *testing.T) {
	db := procurementTestStore(t)
	ctx := t.Context()
	key := entities.ProcurementKey{Source: "qualification-" + rand.Text(), ExternalID: "1"}
	card := entities.ProcurementCard{
		ProcurementSummary: entities.ProcurementSummary{
			Key: key, Number: "1", Status: entities.ProcurementStatusOpen,
		},
	}
	require.NoError(t, db.saveSummary(ctx, card.ProcurementSummary, time.Time{}))
	t.Cleanup(func() {
		_, _ = db.db.ExecContext(context.Background(), "DELETE FROM procurement_work WHERE source = $1", key.Source)
		_, _ = db.db.ExecContext(context.Background(), "DELETE FROM procurement WHERE source=$1 AND external_id=$2",
			key.Source, key.ExternalID)
	})
	_, err := db.db.ExecContext(ctx, "DELETE FROM procurement_work WHERE source = $1", key.Source)
	require.NoError(t, err)
	version, data, err := encodeCard(card)
	require.NoError(t, err)
	_, err = db.saveCardVersion(ctx, key, card, version, data)
	require.NoError(t, err)

	pipeline := "v1-" + rand.Text()
	schedule := func() {
		t.Helper()
		_, cursorErr := db.db.ExecContext(ctx, `
			UPDATE procurement_qualification_cursor SET source = $1, external_id = '' WHERE singleton
		`, key.Source)
		require.NoError(t, cursorErr)
		require.NoError(t, db.ScheduleQualification(ctx, pipeline, 1))
	}
	require.NoError(t, db.enqueueWork(ctx, key, entities.ProcurementStageCard, "", false))
	snapshot, err := db.qualificationInput(ctx, key, pipeline)
	require.NoError(t, err)
	require.False(t, snapshot.WaitingForImport())
	require.Equal(t, version, snapshot.CardVersion)
	schedule()
	abandoned, err := db.ClaimQualification(ctx, pipeline)
	require.NoError(t, err)
	require.NotNil(t, abandoned)
	_, err = db.db.ExecContext(ctx, `
		UPDATE procurement_qualification SET lease_until = $2 WHERE source = $1
	`, key.Source, time.Now().Add(-time.Minute))
	require.NoError(t, err)
	lease, err := db.ClaimQualification(ctx, pipeline)
	require.NoError(t, err)
	require.NotNil(t, lease)
	require.NotEqual(t, abandoned.LeaseToken, lease.LeaseToken)

	saved := []entities.QualificationAdmission{
		{State: entities.QualificationAdmitted, Selection: entities.QualificationFull},
	}
	require.ErrorIs(t, db.SaveQualification(ctx, *abandoned, saved, nil), storage.ErrStaleQualification)
	require.NoError(t, db.SaveQualification(ctx, *lease, saved, nil))
	schedule()
	unchecked, err := db.ClaimQualification(ctx, pipeline)
	require.NoError(t, err)
	require.Nil(t, unchecked)

	require.NoError(t, db.enqueueWork(ctx, key, entities.ProcurementStageCard, "", false))
	refreshing, admissions, err := db.ReadQualification(ctx, key, pipeline)
	require.NoError(t, err)
	require.Equal(t, snapshot.Version, refreshing.Version)
	require.Equal(t, saved, admissions, "routine refresh must preserve the last complete result")

	observed := card.ProcurementSummary
	updated := time.Now().UTC()
	observed.UpdatedAt = &updated
	require.NoError(t, db.saveSummary(ctx, observed, time.Time{}))
	same, admissions, err := db.ReadQualification(ctx, key, pipeline)
	require.NoError(t, err)
	require.Equal(t, snapshot.Version, same.Version)
	require.Equal(t, saved, admissions)
	schedule()
	unchecked, err = db.ClaimQualification(ctx, pipeline)
	require.NoError(t, err)
	require.Nil(t, unchecked)

	saveRefreshedCard := func(card entities.ProcurementCard) {
		t.Helper()
		token := rand.Text()
		_, claimErr := db.db.ExecContext(ctx, `
			UPDATE procurement_work SET lease_token = $3, lease_until = now() + INTERVAL '1 minute'
			WHERE (source, external_id, stage, file_key) = ($1, $2, 'card', '')
		`, key.Source, key.ExternalID, token)
		require.NoError(t, claimErr)
		require.NoError(t, db.SaveProcurementCard(ctx, entities.ProcurementClaim{
			Key: key, Stage: entities.ProcurementStageCard, Token: token,
		}, card))
	}

	tentative := observed
	tentative.Title = "Предварительное название"
	require.NoError(t, db.saveSummary(ctx, tentative, time.Time{}))
	requireAnalysisPending(t, db, key, boolPointer(true))
	tentativeSnapshot, _, err := db.ReadQualification(ctx, key, pipeline)
	require.NoError(t, err)
	require.True(t, tentativeSnapshot.WaitingForImport())
	saveRefreshedCard(card)
	requireAnalysisPending(t, db, key, boolPointer(false))
	confirmedUnchanged, admissions, err := db.ReadQualification(ctx, key, pipeline)
	require.NoError(t, err)
	require.Equal(t, snapshot.Version, confirmedUnchanged.Version)
	require.Equal(t, saved, admissions)
	schedule()
	unchecked, err = db.ClaimQualification(ctx, pipeline)
	require.NoError(t, err)
	require.Nil(t, unchecked)

	// Simulate a scheduled retry still in flight when the listing changes.
	_, err = db.db.ExecContext(ctx, `
		UPDATE procurement_qualification SET retry_at = now() WHERE (source, external_id) = ($1, $2)
	`, key.Source, key.ExternalID)
	require.NoError(t, err)
	inFlight, err := db.ClaimQualification(ctx, pipeline)
	require.NoError(t, err)
	require.NotNil(t, inFlight)

	card.Title = "Изменённая закупка"
	require.NoError(t, db.saveSummary(ctx, card.ProcurementSummary, time.Time{}))
	pending, admissions, err := db.ReadQualification(ctx, key, pipeline)
	require.NoError(t, err)
	require.Empty(t, admissions)
	require.Equal(t, version, pending.CardVersion)
	require.True(t, pending.WaitingForImport())
	require.ErrorIs(t, db.SaveQualification(ctx, *inFlight, saved, nil), storage.ErrStaleQualification)
	schedule()
	unchecked, err = db.ClaimQualification(ctx, pipeline)
	require.NoError(t, err)
	require.Nil(t, unchecked)

	saveRefreshedCard(card)
	schedule()
	recalculated, err := db.ClaimQualification(ctx, pipeline)
	require.NoError(t, err)
	require.NotNil(t, recalculated)
	require.Equal(t, card.Title, recalculated.Card.Title)
	require.NoError(t, db.SaveQualification(ctx, *recalculated, saved, nil))

	// Rows left by the old importer have no listing snapshot.
	require.NoError(t, db.enqueueWork(ctx, key, entities.ProcurementStageCard, "", false))
	_, err = db.db.ExecContext(ctx, `
		UPDATE procurement SET qualification_summary = NULL, next_refresh = now() + INTERVAL '1 hour'
		WHERE (source, external_id) = ($1, $2)
	`, key.Source, key.ExternalID)
	require.NoError(t, err)
	legacyPending, _, err := db.ReadQualification(ctx, key, pipeline)
	require.NoError(t, err)
	require.True(t, legacyPending.WaitingForImport())

	_, err = db.db.ExecContext(ctx, `
		UPDATE procurement SET next_refresh = NULL WHERE (source, external_id) = ($1, $2)
	`, key.Source, key.ExternalID)
	require.NoError(t, err)
	legacyRoutine, _, err := db.ReadQualification(ctx, key, pipeline)
	require.NoError(t, err)
	require.False(t, legacyRoutine.WaitingForImport())
}

func TestQualificationRetainsVerdictDuringAttachmentRecheck(t *testing.T) {
	db := procurementTestStore(t)
	ctx := t.Context()
	key := entities.ProcurementKey{Source: "qualification-" + rand.Text(), ExternalID: "1"}
	file := entities.ProcurementFile{ID: "spec", Name: "spec.txt", URL: "https://example.test/spec.txt"}
	card := entities.ProcurementCard{
		ProcurementSummary: entities.ProcurementSummary{Key: key, Number: "1", Status: entities.ProcurementStatusOpen},
		Files:              []entities.ProcurementFile{file},
	}
	t.Cleanup(func() {
		_, _ = db.db.ExecContext(context.Background(), "DELETE FROM procurement WHERE source = $1", key.Source)
	})
	require.NoError(t, db.saveSummary(ctx, card.ProcurementSummary, time.Time{}))
	_, err := db.db.ExecContext(ctx, "DELETE FROM procurement_work WHERE source = $1 AND stage = 'card'", key.Source)
	require.NoError(t, err)
	cardVersion, payload, err := encodeCard(card)
	require.NoError(t, err)
	_, err = db.saveCardVersion(ctx, key, card, cardVersion, payload)
	require.NoError(t, err)
	require.NoError(t, db.updateFiles(ctx, key, card.Files, true))
	fileKey := fingerprint([]byte("\x00" + file.ID))

	storeAttachment := func(hash string) {
		t.Helper()
		token := rand.Text()
		_, claimErr := db.db.ExecContext(ctx, `
			UPDATE procurement_work SET lease_token = $4, lease_until = now() + INTERVAL '1 minute'
			WHERE (source, external_id, stage, file_key) = ($1, $2, 'attachment', $3)
		`, key.Source, key.ExternalID, fileKey, token)
		require.NoError(t, claimErr)
		claim := entities.ProcurementClaim{
			Key:     key,
			Stage:   entities.ProcurementStageAttachment,
			FileKey: fileKey,
			Token:   token,
		}
		require.NoError(t, db.SaveProcurementAttachment(ctx, claim, entities.ProcurementAttachment{
			Object: &entities.ProcurementObject{SHA256: hash},
		}))
	}
	pipeline := "v1-" + rand.Text()
	missing, err := db.qualificationInput(ctx, key, pipeline)
	require.NoError(t, err)
	require.NoError(t, db.scheduleQualificationInput(ctx, missing))
	got, err := db.ClaimQualification(ctx, pipeline)
	require.NoError(t, err)
	require.Nil(t, got)

	storeAttachment("first-body")
	ready, err := db.qualificationInput(ctx, key, pipeline)
	require.NoError(t, err)
	require.NoError(t, db.scheduleQualificationInput(ctx, ready))
	got, err = db.ClaimQualification(ctx, pipeline)
	require.NoError(t, err)
	require.NotNil(t, got)
	saved := []entities.QualificationAdmission{{State: entities.QualificationReview}}
	retry := time.Now().Add(-time.Second)
	require.NoError(t, db.SaveQualification(ctx, *got, saved, &retry))

	require.NoError(t, db.enqueueWork(ctx, key, entities.ProcurementStageAttachment, fileKey, false))
	refreshing, admissions, err := db.ReadQualification(ctx, key, pipeline)
	require.NoError(t, err)
	require.False(t, refreshing.WaitingForImport())
	require.Equal(t, ready.Version, refreshing.Version)
	require.Empty(t, admissions, "retrying qualification must not expose the previous verdict")
	got, err = db.ClaimQualification(ctx, pipeline)
	require.NoError(t, err)
	require.NotNil(t, got)
	require.Equal(t, "first-body", got.Documents[0].Object.SHA256)

	file.URL = "https://example.test/spec.txt?X-Amz-Signature=rotated"
	card.Files[0] = file
	require.NoError(t, db.updateFiles(ctx, key, card.Files, false))
	resigned, admissions, err := db.ReadQualification(ctx, key, pipeline)
	require.NoError(t, err)
	require.Equal(t, ready.Version, resigned.Version)
	require.Empty(t, admissions)

	file.URL = "https://example.test/spec-revised.txt"
	card.Files[0] = file
	cardVersion, payload, err = encodeCard(card)
	require.NoError(t, err)
	_, err = db.saveCardVersion(ctx, key, card, cardVersion, payload)
	require.NoError(t, err)
	require.NoError(t, db.updateFiles(ctx, key, card.Files, true))
	changedFile, admissions, err := db.ReadQualification(ctx, key, pipeline)
	require.NoError(t, err)
	require.True(t, changedFile.WaitingForImport())
	require.Empty(t, admissions)
	require.ErrorIs(t, db.SaveQualification(ctx, *got, saved, nil), storage.ErrStaleQualification)

	storeAttachment("replacement-body")
	changed, admissions, err := db.ReadQualification(ctx, key, pipeline)
	require.NoError(t, err)
	require.NotEqual(t, ready.Version, changed.Version)
	require.Empty(t, admissions)
	require.NoError(t, db.scheduleQualificationInput(ctx, changed))
	_, admissions, err = db.ReadQualification(ctx, key, pipeline)
	require.NoError(t, err)
	require.Empty(t, admissions, "scheduled input must not expose admission retained only for lot identity")
	got, err = db.ClaimQualification(ctx, pipeline)
	require.NoError(t, err)
	require.NotNil(t, got)
	require.Equal(t, "replacement-body", got.Documents[0].Object.SHA256)
	require.NoError(t, db.SaveQualification(ctx, *got, saved, nil))
	requireAnalysisPending(t, db, key, boolPointer(false))
	_, admissions, err = db.ReadQualification(ctx, key, pipeline)
	require.NoError(t, err)
	require.Equal(t, saved, admissions)
	require.NoError(t, db.enqueueWork(ctx, key, entities.ProcurementStageAttachment, fileKey, false))
	storeAttachment("replacement-body")
	requireAnalysisPending(t, db, key, boolPointer(false))
	unchanged, admissions, err := db.ReadQualification(ctx, key, pipeline)
	require.NoError(t, err)
	require.Equal(t, changed.Version, unchanged.Version)
	require.Equal(t, saved, admissions)
	require.NoError(t, db.scheduleQualificationInput(ctx, unchanged))
	got, err = db.ClaimQualification(ctx, pipeline)
	require.NoError(t, err)
	require.Nil(t, got)

	require.NoError(t, db.enqueueWork(ctx, key, entities.ProcurementStageAttachment, fileKey, false))
	storeAttachment("new-content-with-same-url")
	requireAnalysisPending(t, db, key, boolPointer(true))
	changed, admissions, err = db.ReadQualification(ctx, key, pipeline)
	require.NoError(t, err)
	require.Empty(t, admissions)
	require.NoError(t, db.scheduleQualificationInput(ctx, changed))
	got, err = db.ClaimQualification(ctx, pipeline)
	require.NoError(t, err)
	require.NotNil(t, got)
	require.Equal(t, "new-content-with-same-url", got.Documents[0].Object.SHA256)
	require.NoError(t, db.SaveQualification(ctx, *got, saved, nil))

	require.NoError(t, db.updateFiles(ctx, key, nil, true))
	require.NoError(t, db.updateFiles(ctx, key, card.Files, true))
	returned, admissions, err := db.ReadQualification(ctx, key, pipeline)
	require.NoError(t, err)
	require.True(t, returned.WaitingForImport())
	require.Nil(t, returned.Documents[0].Object)
	require.Empty(t, admissions)
}

func requireAnalysisPending(
	t *testing.T,
	db *Storage,
	key entities.ProcurementKey,
	want *bool,
) {

	t.Helper()
	var value sql.NullBool
	require.NoError(t, db.db.GetContext(t.Context(), &value, `
		SELECT analysis_pending FROM procurement WHERE (source, external_id) = ($1, $2)
	`, key.Source, key.ExternalID))
	if want == nil {
		require.False(t, value.Valid)
		return
	}
	require.True(t, value.Valid)
	require.Equal(t, *want, value.Bool)
}

func boolPointer(value bool) *bool { return &value }

func TestQualificationRequeuesHistoricalTruncatedVerdicts(t *testing.T) {
	db := procurementTestStore(t)
	ctx := t.Context()
	origin := "qualification-" + rand.Text()
	t.Cleanup(func() {
		cleanupTenderReadData(t, db, origin)
	})
	tests := []struct {
		id      string
		reason  entities.QualificationReasonCode
		ready   bool
		retry   bool
		pending bool
		stale   bool
	}{
		{id: "truncated", reason: entities.QualificationTruncatedEvidence, ready: true, retry: true, pending: true},
		{id: "complete-review", reason: entities.QualificationMissingEvidence, ready: true},
		{
			id: "stale-valid-sha", reason: entities.QualificationMissingEvidence,
			ready: true, retry: true, pending: true, stale: true,
		},
		{id: "import-pending", reason: entities.QualificationTruncatedEvidence, pending: true},
	}
	pipeline := "same-pipeline"
	for _, test := range tests {
		card := entities.ProcurementCard{ProcurementSummary: entities.ProcurementSummary{
			Key:    entities.ProcurementKey{Source: origin, ExternalID: test.id},
			Number: test.id, Status: entities.ProcurementStatusOpen,
		}}
		require.NoError(t, db.saveSummary(ctx, card.ProcurementSummary, time.Time{}))
		if test.ready {
			_, err := db.db.ExecContext(ctx, `
				DELETE FROM procurement_work WHERE source=$1 AND external_id=$2 AND stage='card'
			`, origin, test.id)
			require.NoError(t, err)
			cardVersion, payload, err := encodeCard(card)
			require.NoError(t, err)
			_, err = db.saveCardVersion(ctx, card.Key, card, cardVersion, payload)
			require.NoError(t, err)
		}
		input, err := db.qualificationInput(ctx, card.Key, pipeline)
		require.NoError(t, err)
		storedVersion := input.Version
		if test.stale {
			storedVersion = strings.Repeat("a", 64)
		}
		_, err = db.db.ExecContext(ctx, `
			INSERT INTO procurement_qualification (source, external_id, input_version, pipeline_version, admission)
			VALUES ($1,$2,$3,$4,
				jsonb_build_array(jsonb_build_object('state','review','conditions',
					jsonb_build_array(jsonb_build_object('reasonCode',$5::STRING)))))
		`, origin, test.id, storedVersion, pipeline, string(test.reason))
		require.NoError(t, err)
	}
	_, err := db.db.ExecContext(ctx, `
		UPDATE procurement SET analysis_pending=NULL WHERE source=$1
	`, origin)
	require.NoError(t, err)
	remaining := true
	for remaining {
		processed, more, reconcileErr := db.ReconcileLegacyTenderAnalysis(ctx, pipeline, 1)
		require.NoError(t, reconcileErr)
		require.Positive(t, processed)
		remaining = more
	}
	for _, test := range tests {
		requireAnalysisPending(t, db, entities.ProcurementKey{Source: origin, ExternalID: test.id},
			boolPointer(test.pending))
	}
	_, err = db.db.ExecContext(ctx, `
		UPDATE procurement_qualification_cursor SET source=$1, external_id='' WHERE singleton
	`, origin)
	require.NoError(t, err)
	require.NoError(t, db.ScheduleQualification(ctx, pipeline, len(tests)))
	for _, test := range tests {
		var queued bool
		require.NoError(t, db.db.GetContext(ctx, &queued, `
			SELECT retry_at IS NOT NULL FROM procurement_qualification
			WHERE (source,external_id)=($1,$2)
		`, origin, test.id))
		require.Equal(t, test.retry, queued, test.id)
		requireAnalysisPending(t, db, entities.ProcurementKey{Source: origin, ExternalID: test.id},
			boolPointer(test.pending))
		var admission []byte
		require.NoError(t, db.db.GetContext(ctx, &admission, `
			SELECT admission FROM procurement_qualification WHERE (source,external_id)=($1,$2)
		`, origin, test.id))
		if test.pending {
			require.Empty(t, admission, "pending input must not expose a verdict to an older reader")
		} else {
			require.NotEmpty(t, admission)
		}
	}
}

func TestRebuildTenderStateRepairsLegacyCardWithoutChangingQualificationWork(t *testing.T) {
	db := procurementTestStore(t)
	ctx := t.Context()
	source := "qualification-rebuild-" + rand.Text()
	key := entities.ProcurementKey{Source: source, ExternalID: "1"}
	pipeline := "qualification-v1"
	deadline := time.Now().Add(time.Hour)
	card := entities.ProcurementCard{ProcurementSummary: entities.ProcurementSummary{
		Key: key, Number: "1", Title: "Old title", Status: entities.ProcurementStatusOpen, Deadline: &deadline,
	}}
	require.NoError(t, db.saveSummary(ctx, card.ProcurementSummary, time.Time{}))
	t.Cleanup(func() { cleanupTenderReadData(t, db, source) })
	_, err := db.db.ExecContext(ctx, `DELETE FROM procurement_work WHERE source=$1`, source)
	require.NoError(t, err)
	oldVersion, oldPayload, err := encodeCard(card)
	require.NoError(t, err)
	_, err = db.saveCardVersion(ctx, key, card, oldVersion, oldPayload)
	require.NoError(t, err)
	input, err := db.qualificationInput(ctx, key, pipeline)
	require.NoError(t, err)
	retryAt := time.Now().Add(5 * time.Minute).UTC().Truncate(time.Microsecond)
	leaseUntil := retryAt.Add(5 * time.Minute)
	admission := `[{"state":"admitted","evaluationState":"current"}]`
	_, err = db.db.ExecContext(ctx, `
		INSERT INTO procurement_qualification(
			source,external_id,input_version,pipeline_version,admission,retry_at,attempts,lease_token,lease_until
		) VALUES ($1,$2,$3,$4,$5::JSONB,$6,2,'legacy-lease',$7)
	`, key.Source, key.ExternalID, input.Version, pipeline, admission, retryAt, leaseUntil)
	require.NoError(t, err)
	_, err = db.db.ExecContext(ctx, `
		UPDATE procurement SET analysis_pending=false WHERE (source,external_id)=($1,$2)
	`, key.Source, key.ExternalID)
	require.NoError(t, err)

	card.Title = "Changed by legacy writer"
	newVersion, newPayload, err := encodeCard(card)
	require.NoError(t, err)
	_, err = db.db.ExecContext(ctx, `
		INSERT INTO procurement_card_version(source,external_id,hash,card) VALUES ($1,$2,$3,$4::JSONB)
	`, key.Source, key.ExternalID, newVersion, string(newPayload))
	require.NoError(t, err)
	_, err = db.db.ExecContext(ctx, `
		UPDATE procurement SET card_hash=$3 WHERE (source,external_id)=($1,$2)
	`, key.Source, key.ExternalID, newVersion)
	require.NoError(t, err)

	require.NoError(t, db.RebuildTenderState(ctx, key, entities.ProcurementFixtureSettings{
		QualificationVersion: pipeline,
	}))
	requireAnalysisPending(t, db, key, boolPointer(true))
	var snapshotTitle string
	require.NoError(t, db.db.GetContext(ctx, &snapshotTitle, `
		SELECT qualification_summary->'read'->'card'->>'title' FROM procurement
		WHERE (source,external_id)=($1,$2)
	`, key.Source, key.ExternalID))
	require.Equal(t, card.Title, snapshotTitle)
	var stored struct {
		InputVersion string    `db:"input_version"`
		Admission    string    `db:"admission"`
		RetryAt      time.Time `db:"retry_at"`
		Attempts     int       `db:"attempts"`
		LeaseToken   string    `db:"lease_token"`
		LeaseUntil   time.Time `db:"lease_until"`
	}
	require.NoError(t, db.db.GetContext(ctx, &stored, `
		SELECT input_version,admission::STRING AS admission,retry_at,attempts,lease_token,lease_until
		FROM procurement_qualification WHERE (source,external_id)=($1,$2)
	`, key.Source, key.ExternalID))
	require.Equal(t, input.Version, stored.InputVersion)
	require.JSONEq(t, admission, stored.Admission)
	require.WithinDuration(t, retryAt, stored.RetryAt, time.Microsecond)
	require.Equal(t, 2, stored.Attempts)
	require.Equal(t, "legacy-lease", stored.LeaseToken)
	require.WithinDuration(t, leaseUntil, stored.LeaseUntil, time.Microsecond)
}

func TestQualificationIsClaimedByDeadlineFirst(t *testing.T) {
	db := procurementTestStore(t)
	ctx := t.Context()
	source := "priority-" + rand.Text()
	version := "v9-" + rand.Text()
	now := time.Now().UTC()
	// Scheduled in alphabetical order, as the cursor does: the urgent one comes last.
	cases := []struct {
		id       string
		deadline *time.Time
	}{
		{"a-no-date", nil},
		{"b-far", timePointer(now.Add(60 * 24 * time.Hour))},
		{"c-soon", timePointer(now.Add(36 * time.Hour))},
	}
	for _, c := range cases {
		key := entities.ProcurementKey{Source: source, ExternalID: c.id}
		_, err := db.db.ExecContext(ctx, `
			INSERT INTO procurement (source, external_id, number, summary, status)
			VALUES ($1, $2, '1', '{"status":"open","title":"Лицензия ПО"}'::JSONB, 'open')
		`, key.Source, key.ExternalID)
		require.NoError(t, err)
		t.Cleanup(func() {
			_, _ = db.db.ExecContext(context.Background(),
				"DELETE FROM procurement WHERE source=$1 AND external_id=$2", key.Source, key.ExternalID)
		})
		card := entities.ProcurementCard{ProcurementSummary: entities.ProcurementSummary{
			Key: key, Number: "1", Status: entities.ProcurementStatusOpen, Deadline: c.deadline,
		}}
		cardVersion, payload, err := encodeCard(card)
		require.NoError(t, err)
		_, err = db.saveCardVersion(ctx, key, card, cardVersion, payload)
		require.NoError(t, err)
		require.NoError(t, db.RunInTx(ctx, func(txCtx context.Context) error {
			input, loadErr := db.qualificationInput(txCtx, key, version)
			if loadErr != nil {
				return loadErr
			}
			return db.scheduleQualificationInput(txCtx, input)
		}))
	}
	var order []string
	for range cases {
		input, err := db.ClaimQualification(ctx, version)
		require.NoError(t, err)
		require.NotNil(t, input)
		order = append(order, input.Key.ExternalID)
	}
	// the urgent one jumps the queue; the others keep the order they were scheduled in
	require.Equal(t, []string{"c-soon", "a-no-date", "b-far"}, order)
}

func timePointer(value time.Time) *time.Time { return &value }
