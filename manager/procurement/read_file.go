package procurement

import (
	"context"
	"slices"
	"time"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

func (m *TenderReadManager) GetFile(
	ctx context.Context, _ time.Time, id, fileID string,
) (entities.TenderReadFile, bool, error) {

	key, lot, err := tenderID(id)
	if err != nil || fileID == "" {
		//nolint:nilerr // Match Get's response for a malformed tender ID.
		return entities.TenderReadFile{}, false, nil
	}
	var files []entities.TenderReadFile
	err = m.store.RunInReadTx(ctx, func(txCtx context.Context) error {
		files = nil
		procedure, found, readErr := m.store.ReadTenderFileAccess(txCtx, key, m.settings)
		if readErr != nil || !found {
			return readErr
		}
		admissions := tenderVisibleAdmissions(procedure, m.settings.QualificationVersion)
		visible := slices.ContainsFunc(admissions, func(admission entities.QualificationAdmission) bool {
			return admission.LotID == lot
		})
		if !visible {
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
	byIdentity := make(map[string]int, len(rows))
	for i, row := range rows {
		byIdentity[entities.ProcurementFileIdentity(row.File)] = i
	}
	used := make([]bool, len(rows))
	for _, file := range card.Files {
		if file.LotID != "" && file.LotID != lot {
			continue
		}
		i, found := byIdentity[entities.ProcurementFileIdentity(file)]
		if !found {
			files = append(files, TenderFile{Name: file.Name, URL: file.URL})
		} else if !used[i] {
			files = append(files, projectTenderFile(rows[i]))
			used[i] = true
		}
	}
	// Partial source snapshots can retain active files absent from the latest card.
	for i, row := range rows {
		if !used[i] {
			files = append(files, projectTenderFile(row))
		}
	}
	return files
}

func projectTenderFile(row entities.TenderReadFile) TenderFile {
	file := TenderFile{
		ID: row.FileKey, Name: row.File.Name, URL: row.File.URL, OriginalHash: row.OriginalHash,
		PreviewState: row.PreviewState, HasOriginal: row.Original != nil,
	}
	if row.Original != nil && row.Original.DownloadName != "" {
		file.Name = row.Original.DownloadName
	}
	return file
}
