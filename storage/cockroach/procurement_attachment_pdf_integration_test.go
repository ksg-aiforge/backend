package cockroach

import (
	"context"
	"crypto/rand"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/storage"
)

func TestAttachmentPDFVersionFence(t *testing.T) {
	db := procurementTestStore(t)
	key, fileKey := preparePDFTestFile(t, db)
	first := savePDFTestOriginal(t, db, key, fileKey, "a")
	a := claimPDFTestFile(t, db, key)
	savePDFTestOriginal(t, db, key, fileKey, "a")
	leased, err := db.ClaimProcurementWork(t.Context(), entities.ProcurementStageAttachmentPDF, 1,
		[]string{key.Source}, "")
	require.NoError(t, err)
	require.Empty(t, leased)
	second := savePDFTestOriginal(t, db, key, fileKey, "b")
	require.Equal(t, first, a.AttachmentPDF.Original)
	require.ErrorIs(t, db.SaveProcurementAttachmentPDF(t.Context(), a, first), storage.ErrStaleLease)
	b := claimPDFTestFile(t, db, key)
	require.Equal(t, second, b.AttachmentPDF.Original)

	_, err = db.db.ExecContext(t.Context(), `
		UPDATE procurement SET status='awaiting_open' WHERE (source,external_id)=($1,$2)
	`, key.Source, key.ExternalID)
	require.NoError(t, err)
	require.NoError(t, db.SaveProcurementAttachmentPDF(t.Context(), b, second))

	files, err := db.ReadTenderFiles(t.Context(), key, "", fileKey)
	require.NoError(t, err)
	require.Len(t, files, 1)
	require.Equal(t, second, *files[0].Preview)

	_, err = db.db.ExecContext(t.Context(), `
		UPDATE procurement SET status='open' WHERE (source,external_id)=($1,$2)
	`, key.Source, key.ExternalID)
	require.NoError(t, err)
	c := savePDFTestOriginal(t, db, key, fileKey, "c")
	candidate := claimPDFTestFile(t, db, key)
	savePDFTestOriginal(t, db, key, fileKey, "b")
	require.ErrorIs(t, db.SaveProcurementAttachmentPDF(t.Context(), candidate, c), storage.ErrStaleLease)
	files, err = db.ReadTenderFiles(t.Context(), key, "", fileKey)
	require.NoError(t, err)
	require.Len(t, files, 1)
	require.Equal(t, second, *files[0].Preview)
}

func TestAttachmentPDFBackfill(t *testing.T) {
	db := procurementTestStore(t)
	key, fileKey := preparePDFTestFile(t, db)
	savePDFTestOriginal(t, db, key, fileKey, "a")
	_, err := db.db.ExecContext(t.Context(), `
		DELETE FROM procurement_work WHERE (source,external_id,stage)=($1,$2,'attachment_pdf')
	`, key.Source, key.ExternalID)
	require.NoError(t, err)
	count, err := db.EnqueueMissingProcurementAttachmentPDFs(t.Context(), 100)
	require.NoError(t, err)
	require.Positive(t, count)
	claim := claimPDFTestFile(t, db, key)
	_, err = db.db.ExecContext(t.Context(), `
		UPDATE procurement SET status='awaiting_open' WHERE (source,external_id)=($1,$2)
	`, key.Source, key.ExternalID)
	require.NoError(t, err)
	retry := time.Now().Add(-time.Second)
	require.NoError(t, db.FailProcurementWork(t.Context(), claim, entities.ProcurementWorkFailure{
		Reason: "converter_response", RetryAt: &retry,
	}))
	claim = claimPDFTestFile(t, db, key)
	require.NoError(
		t,
		db.FailProcurementWork(t.Context(), claim, entities.ProcurementWorkFailure{Reason: "size_limit"}),
	)
	_, err = db.EnqueueMissingProcurementAttachmentPDFs(t.Context(), 100)
	require.NoError(t, err)
	claims, err := db.ClaimProcurementWork(t.Context(), entities.ProcurementStageAttachmentPDF, 1,
		[]string{key.Source}, "")
	require.NoError(t, err)
	require.Empty(t, claims)
	files, err := db.ReadTenderFiles(t.Context(), key, "", fileKey)
	require.NoError(t, err)
	require.Equal(t, entities.TenderPreviewUnavailable, files[0].PreviewState)
	require.NotNil(t, files[0].Original)
}

func TestAttachmentPDFBackfillRemovesInactiveWork(t *testing.T) {
	db := procurementTestStore(t)
	inactiveKey, inactiveFile := preparePDFTestFile(t, db)
	activeKey, activeFile := preparePDFTestFile(t, db)
	savePDFTestOriginal(t, db, inactiveKey, inactiveFile, "a")
	savePDFTestOriginal(t, db, activeKey, activeFile, "b")
	ctx := t.Context()

	// The old writer deactivated the file without clearing the PDF stage.
	_, err := db.db.ExecContext(ctx, `
		UPDATE procurement_file SET active=false WHERE (source,external_id,file_key)=($1,$2,$3)
	`, inactiveKey.Source, inactiveKey.ExternalID, inactiveFile)
	require.NoError(t, err)
	for range 2 {
		_, err = db.EnqueueMissingProcurementAttachmentPDFs(ctx, 100)
		require.NoError(t, err)
	}
	var remaining []string
	require.NoError(t, db.db.SelectContext(ctx, &remaining, `
		SELECT source FROM procurement_work WHERE stage='attachment_pdf' AND source IN ($1,$2)
	`, inactiveKey.Source, activeKey.Source))
	require.Equal(t, []string{activeKey.Source}, remaining)
}

func TestTenderFileReadScope(t *testing.T) {
	db := procurementTestStore(t)
	key, commonKey := preparePDFTestFile(t, db)
	ctx := t.Context()
	lotKeys := make(map[string]string)
	for _, lot := range []string{"a", "b"} {
		file := entities.ProcurementFile{ID: "terms", LotID: lot, Name: "Lot terms", URL: "https://example.test/" + lot}
		fileKey := fingerprint([]byte(procurementFileID(file)))
		require.NoError(t, db.RunInTx(ctx, func(ctx context.Context) error {
			return db.saveFile(ctx, key, fileKey, file, false)
		}))
		lotKeys[lot] = fileKey
	}
	files, err := db.ReadTenderFiles(ctx, key, "a", "")
	require.NoError(t, err)
	require.Len(t, files, 2)
	require.ElementsMatch(t, []string{commonKey, lotKeys["a"]}, []string{files[0].FileKey, files[1].FileKey})

	files, err = db.ReadTenderFiles(ctx, key, "a", lotKeys["b"])
	require.NoError(t, err)
	require.Empty(t, files)
}

func preparePDFTestFile(t *testing.T, db *Storage) (entities.ProcurementKey, string) {
	t.Helper()
	key := entities.ProcurementKey{Source: "preview-" + rand.Text(), ExternalID: "request"}
	deadline := time.Now().Add(time.Hour)
	t.Cleanup(func() { cleanupTenderReadData(t, db, key.Source) })
	insertTenderReadProcedure(t, db, key.Source, key.ExternalID, deadline, "test", false)
	_, err := db.db.ExecContext(t.Context(), `
		UPDATE procurement SET status='open' WHERE (source,external_id)=($1,$2)
	`, key.Source, key.ExternalID)
	require.NoError(t, err)
	file := entities.ProcurementFile{ID: "terms", Name: "Terms.docx", URL: "https://example.test/terms"}
	fileKey := fingerprint([]byte(procurementFileID(file)))
	require.NoError(t, db.RunInTx(t.Context(), func(ctx context.Context) error {
		return db.saveFile(ctx, key, fileKey, file, false)
	}))
	return key, fileKey
}

func savePDFTestOriginal(
	t *testing.T, db *Storage, key entities.ProcurementKey, fileKey, digit string,
) entities.ProcurementObject {

	t.Helper()
	ctx := t.Context()
	require.NoError(t, db.enqueueWork(ctx, key, entities.ProcurementStageAttachment, fileKey, true))
	claims, err := db.ClaimProcurementWork(
		ctx,
		entities.ProcurementStageAttachment,
		1,
		[]string{key.Source},
		key.Source,
	)
	require.NoError(t, err)
	require.Len(t, claims, 1)
	hash := strings.Repeat(digit, 64)
	object := entities.ProcurementObject{Key: "sha256/" + hash, SHA256: hash, DownloadName: "Terms.docx"}
	require.NoError(t, db.SaveProcurementAttachment(ctx, claims[0], entities.ProcurementAttachment{Object: &object}))
	return object
}

func claimPDFTestFile(t *testing.T, db *Storage, key entities.ProcurementKey) entities.ProcurementClaim {
	t.Helper()
	claims, err := db.ClaimProcurementWork(
		t.Context(),
		entities.ProcurementStageAttachmentPDF,
		1,
		[]string{key.Source},
		"",
	)
	require.NoError(t, err)
	require.Len(t, claims, 1)
	require.Equal(t, key, claims[0].Key)
	return claims[0]
}

func TestAttachmentPDFRetriesAfterFileMetadataChangeWithSameBytes(t *testing.T) {
	db := procurementTestStore(t)
	ctx := t.Context()
	key, fileKey := preparePDFTestFile(t, db)
	original := savePDFTestOriginal(t, db, key, fileKey, "a")
	prior := claimPDFTestFile(t, db, key)
	require.NoError(t, db.FailProcurementWork(ctx, prior, entities.ProcurementWorkFailure{
		Reason: "invalid_file_name",
	}))

	file := prior.File
	file.Name = "Updated terms.docx"
	require.NoError(t, db.RunInTx(ctx, func(ctx context.Context) error {
		return db.saveFile(ctx, key, fileKey, file, true)
	}))
	refreshed := savePDFTestOriginal(t, db, key, fileKey, "a")
	require.Equal(t, original.SHA256, refreshed.SHA256)
	retry := claimPDFTestFile(t, db, key)
	require.Equal(t, 1, retry.Attempt)
	require.Equal(t, file.Name, retry.File.Name)
}

func TestAttachmentPDFRetriesAfterDownloadMetadataChangeWithSameBytes(t *testing.T) {
	db := procurementTestStore(t)
	ctx := t.Context()
	key, fileKey := preparePDFTestFile(t, db)
	refreshed := savePDFTestOriginal(t, db, key, fileKey, "a")
	first := claimPDFTestFile(t, db, key)
	require.NoError(t, db.FailProcurementWork(ctx, first, entities.ProcurementWorkFailure{
		Reason: "invalid_file_name",
	}))

	refreshed.DownloadName = "Updated terms.docx"
	refreshed.MediaType = "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
	require.NoError(t, db.enqueueWork(ctx, key, entities.ProcurementStageAttachment, fileKey, true))
	downloads, err := db.ClaimProcurementWork(ctx, entities.ProcurementStageAttachment, 1, []string{key.Source}, "")
	require.NoError(t, err)
	require.Len(t, downloads, 1)
	require.NoError(
		t,
		db.SaveProcurementAttachment(ctx, downloads[0], entities.ProcurementAttachment{Object: &refreshed}),
	)

	retry := claimPDFTestFile(t, db, key)
	require.Equal(t, 1, retry.Attempt)
	require.Equal(t, refreshed, retry.AttachmentPDF.Original)
}
