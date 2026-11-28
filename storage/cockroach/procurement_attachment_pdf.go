package cockroach

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/storage"
)

const resetAttachmentPDFConflict = `
	ON CONFLICT (source,external_id,stage,file_key) DO UPDATE SET
		pdf_source_hash = excluded.pdf_source_hash, retry_at = now(),
		attempts = 0, lease_token = NULL, lease_until = NULL, last_error = NULL
	WHERE procurement_work.pdf_source_hash IS DISTINCT FROM excluded.pdf_source_hash
`

func (s *Storage) enqueueAttachmentPDF(ctx context.Context, key entities.ProcurementKey, fileKey, hash string) error {
	db := s.connection(ctx)
	if _, err := db.ExecContext(ctx, `
		DELETE FROM procurement_work w
		WHERE (w.source,w.external_id,w.stage,w.file_key)=($1,$2,'attachment_pdf',$3)
		AND EXISTS (
			SELECT 1 FROM procurement_file_version v
			WHERE (v.source,v.external_id,v.file_key,v.hash)=($1,$2,$3,$4) AND v.pdf_object IS NOT NULL
		)
	`, key.Source, key.ExternalID, fileKey, hash); err != nil {
		return fmt.Errorf("clearing completed attachment PDF work: %w", err)
	}
	if _, err := db.ExecContext(ctx, `
		INSERT INTO procurement_work (source,external_id,stage,file_key,pdf_source_hash,retry_at)
		SELECT source,external_id,'attachment_pdf',file_key,hash,now()
		FROM procurement_file_version
		WHERE (source,external_id,file_key,hash)=($1,$2,$3,$4) AND pdf_object IS NULL
	`+resetAttachmentPDFConflict, key.Source, key.ExternalID, fileKey, hash); err != nil {
		return fmt.Errorf("enqueuing attachment PDF: %w", err)
	}
	return nil
}

func (s *Storage) EnqueueMissingProcurementAttachmentPDFs(ctx context.Context, limit int) (int, error) {
	var count int64
	err := s.RunInTx(ctx, func(ctx context.Context) error {
		if err := s.removeInactiveAttachmentPDFWork(ctx, limit); err != nil {
			return err
		}
		result, err := s.connection(ctx).ExecContext(ctx, `
			INSERT INTO procurement_work (source,external_id,stage,file_key,pdf_source_hash,retry_at)
			SELECT f.source,f.external_id,'attachment_pdf',f.file_key,v.hash,now()
			FROM procurement_file f
			JOIN procurement_file_version v
				ON (v.source,v.external_id,v.file_key,v.hash)=(f.source,f.external_id,f.file_key,f.content_hash)
			LEFT JOIN procurement_work w
				ON (w.source,w.external_id,w.stage,w.file_key)=(f.source,f.external_id,'attachment_pdf',f.file_key)
			WHERE f.active AND v.pdf_object IS NULL AND w.pdf_source_hash IS DISTINCT FROM v.hash
			ORDER BY f.source,f.external_id,f.file_key LIMIT $1
		`+resetAttachmentPDFConflict, limit)
		if err != nil {
			return fmt.Errorf("enqueuing historical attachment PDFs: %w", err)
		}
		count, err = result.RowsAffected()
		return err
	})
	return int(count), err
}

func (s *Storage) removeInactiveAttachmentPDFWork(ctx context.Context, limit int) error {
	_, err := s.connection(ctx).ExecContext(ctx, `
		WITH inactive AS (
			SELECT w.source,w.external_id,w.file_key
			FROM procurement_work w
			WHERE w.stage='attachment_pdf' AND NOT EXISTS (
				SELECT 1 FROM procurement_file f
				WHERE (f.source,f.external_id,f.file_key)=(w.source,w.external_id,w.file_key) AND f.active
			)
			ORDER BY w.source,w.external_id,w.file_key LIMIT $1
		)
		DELETE FROM procurement_work w USING inactive
		WHERE (w.source,w.external_id,w.stage,w.file_key)=(inactive.source,inactive.external_id,'attachment_pdf',inactive.file_key)
	`, limit)
	if err != nil {
		return fmt.Errorf("clearing inactive attachment PDF work: %w", err)
	}
	return nil
}

func (s *Storage) claimAttachmentPDF(
	ctx context.Context, limit int, sources []string,
) ([]entities.ProcurementClaim, error) {

	if limit < 1 {
		return nil, nil
	}
	token := rand.Text()
	var claims []entities.ProcurementClaim
	err := s.RunInTx(ctx, func(ctx context.Context) error {
		claims = claims[:0]
		var rows []struct {
			workRow

			File   []byte
			Object []byte
		}
		err := s.connection(ctx).SelectContext(ctx, &rows, `
			WITH due AS (
				SELECT w.source,w.external_id,w.file_key,f.file,v.object
				FROM procurement_work w
				JOIN procurement_file f
					ON (f.source,f.external_id,f.file_key,f.content_hash)=(w.source,w.external_id,w.file_key,w.pdf_source_hash)
				JOIN procurement_file_version v
					ON (v.source,v.external_id,v.file_key,v.hash)=(f.source,f.external_id,f.file_key,f.content_hash)
				WHERE w.stage='attachment_pdf' AND f.active AND v.pdf_object IS NULL AND w.retry_at<=now()
				AND (w.lease_until IS NULL OR w.lease_until<=now())
				AND ($3::STRING[] IS NULL OR w.source=ANY($3::STRING[]))
				ORDER BY w.retry_at,w.source,w.external_id,w.file_key LIMIT $1
			)
			UPDATE procurement_work w SET lease_token=$2, lease_until=now()+INTERVAL '5 minutes', attempts=w.attempts+1
			FROM due WHERE (w.source,w.external_id,w.stage,w.file_key)=(due.source,due.external_id,'attachment_pdf',due.file_key)
			RETURNING w.source,w.external_id,w.file_key,w.attempts,due.file,due.object
		`, limit, token, sources)
		if err != nil {
			return fmt.Errorf("claiming attachment PDF work: %w", err)
		}
		for _, row := range rows {
			claim := entities.ProcurementClaim{
				Key:     entities.ProcurementKey{Source: row.Source, ExternalID: row.ExternalID},
				FileKey: row.FileKey, Stage: entities.ProcurementStageAttachmentPDF, Token: token, Attempt: row.Attempt,
				AttachmentPDF: new(entities.ProcurementAttachmentPDFInput),
			}
			if err = json.Unmarshal(row.File, &claim.File); err != nil {
				return fmt.Errorf("decoding claimed attachment: %w", err)
			}
			if err = json.Unmarshal(row.Object, &claim.AttachmentPDF.Original); err != nil {
				return fmt.Errorf("decoding claimed attachment original: %w", err)
			}
			claims = append(claims, claim)
		}
		return nil
	})
	return claims, err
}

const attachmentPDFFence = `
	WHERE (source,external_id,stage,file_key,pdf_source_hash)=($1,$2,'attachment_pdf',$3,$4)
	AND lease_token=$5 AND lease_until>now()
	AND EXISTS (
		SELECT 1 FROM procurement_file f
		WHERE (f.source,f.external_id,f.file_key,f.content_hash)=($1,$2,$3,$4) AND f.active
	)
`

func (s *Storage) SaveProcurementAttachmentPDF(
	ctx context.Context, claim entities.ProcurementClaim, object entities.ProcurementObject,
) error {

	if claim.Stage != entities.ProcurementStageAttachmentPDF || claim.AttachmentPDF == nil {
		return storage.ErrStaleLease
	}
	data, err := json.Marshal(object)
	if err != nil {
		return fmt.Errorf("encoding attachment PDF: %w", err)
	}
	key, hash := claim.Key, claim.AttachmentPDF.Original.SHA256
	return s.RunInTx(ctx, func(ctx context.Context) error {
		db := s.connection(ctx)
		result, finishErr := db.ExecContext(ctx, `DELETE FROM procurement_work `+attachmentPDFFence,
			key.Source, key.ExternalID, claim.FileKey, hash, claim.Token)
		if err = requireLease(result, finishErr, "finishing attachment PDF"); err != nil {
			return err
		}
		result, err = db.ExecContext(ctx, `
			UPDATE procurement_file_version SET pdf_object=$5::JSONB
			WHERE (source,external_id,file_key,hash)=($1,$2,$3,$4)
		`, key.Source, key.ExternalID, claim.FileKey, hash, string(data))
		return requireLease(result, err, "publishing attachment PDF")
	})
}

func (s *Storage) failAttachmentPDF(
	ctx context.Context, claim entities.ProcurementClaim, failure entities.ProcurementWorkFailure,
) error {

	if claim.AttachmentPDF == nil {
		return storage.ErrStaleLease
	}
	result, err := s.connection(ctx).ExecContext(ctx, `
		UPDATE procurement_work SET lease_token=NULL,lease_until=NULL,retry_at=$6,last_error=$7
	`+attachmentPDFFence, claim.Key.Source, claim.Key.ExternalID, claim.FileKey, claim.AttachmentPDF.Original.SHA256,
		claim.Token, failure.RetryAt, failure.Reason)
	return requireLease(result, err, "recording attachment PDF failure")
}
