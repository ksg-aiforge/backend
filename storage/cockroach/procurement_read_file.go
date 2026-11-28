package cockroach

import (
	"context"
	"encoding/json"
	"fmt"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

func (s *Storage) ReadTenderFiles(
	ctx context.Context, key entities.ProcurementKey, lot, fileKey string,
) ([]entities.TenderReadFile, error) {

	var rows []struct {
		FileKey  string `db:"file_key"`
		File     []byte
		Hash     string
		Original []byte
		Preview  []byte
		State    entities.TenderPreviewState
	}
	err := s.connection(ctx).SelectContext(ctx, &rows, `
		SELECT f.file_key,f.file,coalesce(v.hash,'') AS hash,v.object AS original,v.pdf_object AS preview,
			CASE
				WHEN v.pdf_object IS NOT NULL THEN 'ready'
				WHEN v.hash IS NOT NULL AND pdf.last_error IS NOT NULL AND pdf.retry_at IS NULL THEN 'unavailable'
				WHEN v.hash IS NOT NULL OR download.retry_at IS NOT NULL THEN 'pending'
				ELSE 'unavailable'
			END AS state
		FROM procurement_file f
		LEFT JOIN procurement_file_version v
			ON (v.source,v.external_id,v.file_key,v.hash)=(f.source,f.external_id,f.file_key,f.content_hash)
		LEFT JOIN procurement_work download
			ON (download.source,download.external_id,download.stage,download.file_key)
			=(f.source,f.external_id,'attachment',f.file_key)
		LEFT JOIN procurement_work pdf
			ON (pdf.source,pdf.external_id,pdf.stage,pdf.file_key,pdf.pdf_source_hash)
			=(f.source,f.external_id,'attachment_pdf',f.file_key,v.hash)
		WHERE (f.source,f.external_id)=($1,$2) AND f.active
		AND coalesce(f.file->>'lotId','') IN ('',$3) AND ($4='' OR f.file_key=$4)
		ORDER BY f.file_key
	`, key.Source, key.ExternalID, lot, fileKey)
	if err != nil {
		return nil, fmt.Errorf("reading tender attachment projections: %w", err)
	}
	files := make([]entities.TenderReadFile, 0, len(rows))
	for _, row := range rows {
		file := entities.TenderReadFile{FileKey: row.FileKey, OriginalHash: row.Hash, PreviewState: row.State}
		if err = json.Unmarshal(row.File, &file.File); err != nil {
			return nil, fmt.Errorf("decoding tender attachment: %w", err)
		}
		if len(row.Original) > 0 {
			if err = json.Unmarshal(row.Original, &file.Original); err != nil {
				return nil, fmt.Errorf("decoding tender attachment original: %w", err)
			}
		}
		if len(row.Preview) > 0 {
			if err = json.Unmarshal(row.Preview, &file.Preview); err != nil {
				return nil, fmt.Errorf("decoding tender attachment PDF: %w", err)
			}
		}
		files = append(files, file)
	}
	return files, nil
}
