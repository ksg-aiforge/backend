package procurement

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

func TestTenderFilesFollowSourceOrder(t *testing.T) {
	first := entities.ProcurementFile{LotID: "lot-a", Name: "first", URL: "https://example.test/doc?token=old"}
	currentFirst := first
	currentFirst.URL = "https://example.test/doc?token=new"
	last := entities.ProcurementFile{ID: "last", Name: "last"}
	card := entities.ProcurementCard{Files: []entities.ProcurementFile{
		first, {ID: "other", LotID: "lot-b"}, {ID: "legacy", Name: "legacy"}, last,
	}}
	files := tenderFiles(card, "lot-a", []entities.TenderReadFile{
		{FileKey: "a", File: last},
		{FileKey: "b", File: entities.ProcurementFile{ID: "retained", Name: "retained"}},
		{FileKey: "c", File: currentFirst, Original: &entities.ProcurementObject{DownloadName: "first.docx"}},
	})
	require.Len(t, files, 4)
	require.Equal(t, []string{"c", "", "a", "b"}, []string{files[0].ID, files[1].ID, files[2].ID, files[3].ID})
	require.Equal(t, "first.docx", files[0].Name)
	require.Equal(t, "legacy", files[1].Name)
}

type fileAccessStore struct {
	TenderReadStore

	procedure entities.ProcurementReadProcedure
	fileReads int
}

func (s *fileAccessStore) RunInReadTx(ctx context.Context, fn func(context.Context) error) error {
	return fn(ctx)
}

func (s *fileAccessStore) ReadTenderFileAccess(
	context.Context, entities.ProcurementKey, entities.ProcurementFixtureSettings,
) (entities.ProcurementReadProcedure, bool, error) {

	return s.procedure, true, nil
}

func (s *fileAccessStore) ReadTenderFiles(
	_ context.Context, _ entities.ProcurementKey, _ string, fileID string,
) ([]entities.TenderReadFile, error) {

	s.fileReads++
	return []entities.TenderReadFile{{FileKey: fileID}}, nil
}

func TestGetFileUsesCurrentLotVisibility(t *testing.T) {
	now := time.Now()
	key := entities.ProcurementKey{Source: "source", ExternalID: "request"}
	store := &fileAccessStore{procedure: entities.ProcurementReadProcedure{
		Key: key, SeparateLots: true,
		Card: entities.ProcurementCard{
			ProcurementSummary: entities.ProcurementSummary{Status: entities.ProcurementStatusOpen, Deadline: &now},
			Lots:               []entities.ProcurementLot{{ID: "lot-a"}, {ID: "lot-b"}},
		},
		Admissions: []entities.QualificationAdmission{
			{LotID: "lot-a", State: entities.QualificationAdmitted},
			{LotID: "lot-b", State: entities.QualificationExcluded},
		},
	}}
	manager := NewTenderReadManager(store, entities.ProcurementFixtureSettings{})

	for _, lot := range []string{"lot-b", "unknown", ""} {
		_, found, err := manager.GetFile(t.Context(), now, fixtureID(key, lot), "file")
		require.NoError(t, err)
		require.False(t, found, "lot %q", lot)
	}
	require.Zero(t, store.fileReads)
	file, found, err := manager.GetFile(t.Context(), now, fixtureID(key, "lot-a"), "file")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, "file", file.FileKey)

	store.procedure.QualificationPending = true
	_, found, err = manager.GetFile(t.Context(), now, fixtureID(key, "lot-b"), "file")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, 2, store.fileReads)
}
