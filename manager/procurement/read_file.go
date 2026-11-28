package procurement

import (
	"context"
	"time"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

func (m *TenderReadManager) GetFile(
	ctx context.Context, now time.Time, id, fileID string,
) (entities.TenderReadFile, bool, error) {

	key, lot, err := tenderID(id)
	if err != nil || fileID == "" {
		//nolint:nilerr // Match Get's response for a malformed tender ID.
		return entities.TenderReadFile{}, false, nil
	}
	var files []entities.TenderReadFile
	err = m.store.RunInReadTx(ctx, func(txCtx context.Context) error {
		files = nil
		procedure, found, readErr := m.store.ReadTenderProcedure(txCtx, key, m.settings, now)
		if readErr != nil || !found {
			return readErr
		}
		if _, visible := tenderSummaryForLot(procedure, m.settings.QualificationVersion, lot, now); !visible {
			return nil
		}
		files, readErr = m.store.ReadTenderFiles(txCtx, key, lot, fileID)
		return readErr
	})
	if err != nil || len(files) == 0 {
		return entities.TenderReadFile{}, false, err
	}
	return files[0], true, nil
}

func tenderFiles(card entities.ProcurementCard, lot string, rows []entities.TenderReadFile) []TenderFile {
	files := make([]TenderFile, 0, max(len(rows), len(card.Files)))
	if len(rows) == 0 {
		for _, file := range fixtureFiles(card, lot) {
			files = append(files, TenderFile{Name: file.Name, URL: file.URL})
		}
		return files
	}
	for _, row := range rows {
		file := TenderFile{
			ID: row.FileKey, Name: row.File.Name, URL: row.File.URL, OriginalHash: row.OriginalHash,
			PreviewState: row.PreviewState, HasOriginal: row.Original != nil,
		}
		if row.Original != nil && row.Original.DownloadName != "" {
			file.Name = row.Original.DownloadName
		}
		files = append(files, file)
	}
	return files
}
