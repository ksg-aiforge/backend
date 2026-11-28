package cockroach

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/storage"
)

func (s *Storage) SaveProcurementCard(
	ctx context.Context, claim entities.ProcurementClaim, card entities.ProcurementCard,
) error {

	return s.RunInTx(ctx, func(ctx context.Context) error {
		if err := s.finishWork(ctx, claim); err != nil {
			return err
		}

		snapshot := card
		if snapshot.Status == entities.ProcurementStatusUnknown ||
			snapshot.Status == entities.ProcurementStatusUnconfirmed {

			var current entities.ProcurementStatus
			err := s.connection(ctx).GetContext(ctx, &current,
				"SELECT status FROM procurement WHERE (source, external_id) = ($1, $2)",
				claim.Key.Source, claim.Key.ExternalID)
			if err != nil {
				return fmt.Errorf("reading current procurement status: %w", err)
			}
			if current == entities.ProcurementStatusAwaitingOpen {
				snapshot.Status = entities.ProcurementStatusAwaitingOpen
			}
		}
		version, data, err := encodeCard(snapshot)
		if err != nil {
			return err
		}
		changed, err := s.saveCardVersion(ctx, claim.Key, snapshot, version, data)
		if err != nil {
			return err
		}

		for _, object := range card.Raw {
			if err = s.saveRaw(ctx, claim.Key, "card", object); err != nil {
				return err
			}
		}
		return s.saveProcurementCardFiles(ctx, claim.Key, snapshot, changed)
	})
}

func (s *Storage) saveProcurementCardFiles(
	ctx context.Context,
	key entities.ProcurementKey,
	card entities.ProcurementCard,
	changed bool,
) error {

	if card.Status == entities.ProcurementStatusAwaitingOpen {
		return nil
	}
	if card.AttachmentsComplete {
		if err := s.updateFiles(ctx, key, card.Files, changed); err != nil {
			return err
		}
		return s.reconcileTenderAnalysis(ctx, key)
	}
	if card.Partial && changed {
		if err := s.mergePartialFiles(ctx, key, card.Files); err != nil {
			return err
		}
	}
	return s.reconcileTenderAnalysis(ctx, key)
}

func (s *Storage) mergePartialFiles(
	ctx context.Context,
	key entities.ProcurementKey,
	files []entities.ProcurementFile,
) error {

	for _, file := range files {
		fileKey := fingerprint([]byte(procurementFileID(file)))
		if err := s.saveFile(ctx, key, fileKey, file, false); err != nil {
			return err
		}
	}
	return nil
}

func encodeCard(card entities.ProcurementCard) (string, []byte, error) {
	version := card
	version.UpdatedAt = nil
	version.Files = slices.Clone(card.Files)
	for i := range version.Files {
		version.Files[i].URL = entities.UnsignedProcurementURL(version.Files[i].URL)
	}

	canonical, err := json.Marshal(version)
	if err != nil {
		return "", nil, fmt.Errorf("encoding canonical procurement card: %w", err)
	}
	data, err := json.Marshal(card)
	if err != nil {
		return "", nil, fmt.Errorf("encoding procurement card: %w", err)
	}

	return fingerprint(canonical), data, nil
}

func (s *Storage) saveCardVersion(
	ctx context.Context, key entities.ProcurementKey, card entities.ProcurementCard, hash string, payload []byte,
) (bool, error) {

	db := s.connection(ctx)
	var previous struct {
		Hash    *string `db:"card_hash"`
		Status  entities.ProcurementStatus
		Partial bool `db:"partial"`
	}
	err := db.GetContext(ctx, &previous, `
		SELECT p.card_hash, p.status, coalesce((v.card->>'partial')::BOOL, false) AS partial
		FROM procurement p LEFT JOIN procurement_card_version v
		   ON (v.source,v.external_id,v.hash)=(p.source,p.external_id,p.card_hash)
		WHERE (p.source,p.external_id)=($1,$2)
	`, key.Source, key.ExternalID)
	if err != nil {
		return false, fmt.Errorf("reading procurement card version: %w", err)
	}
	wasWaiting := previous.Status == entities.ProcurementStatusAwaitingOpen
	if card.Partial && previous.Hash != nil && !previous.Partial {
		_, err = db.ExecContext(ctx, `
			UPDATE procurement SET next_refresh=$3, status=CASE WHEN $4::BOOL THEN 'closed' ELSE status END
			WHERE (source,external_id)=($1,$2)
		`, key.Source, key.ExternalID, card.RefreshAt, card.Status == entities.ProcurementStatusClosed)
		if err != nil {
			return false, fmt.Errorf("scheduling refresh of partial procurement card: %w", err)
		}
		if err = s.refreshTenderListProjection(ctx, key); err != nil {
			return false, err
		}
		return false, nil
	}
	listSnapshot, err := encodeTenderListSnapshot(card)
	if err != nil {
		return false, err
	}
	_, err = db.ExecContext(ctx, `
		INSERT INTO procurement_card_version (source, external_id, hash, card)
		VALUES ($1, $2, $3, $4::JSONB)
		ON CONFLICT (source, external_id, hash) DO UPDATE SET last_seen = now()
	`, key.Source, key.ExternalID, hash, string(payload))
	if err != nil {
		return false, fmt.Errorf("saving procurement card version: %w", err)
	}

	_, err = db.ExecContext(ctx, `
		UPDATE procurement SET
		    analysis_pending = CASE WHEN card_hash IS DISTINCT FROM $3 THEN true ELSE analysis_pending END,
		    card_hash = $3, next_refresh = $4, status = $5, last_seen = now(),
		    qualification_summary = coalesce(CASE
		        WHEN ((qualification_summary->'observed') - 'updatedAt') IS DISTINCT FROM (summary - 'updatedAt')
		        THEN jsonb_build_object('observed', summary,
		            'fingerprint', coalesce(qualification_summary->'fingerprint', summary))
		        ELSE qualification_summary END, '{}'::JSONB) || jsonb_build_object('read', $6::JSONB)
		WHERE source = $1 AND external_id = $2
	`, key.Source, key.ExternalID, hash, card.RefreshAt, card.Status, string(listSnapshot))
	if err != nil {
		return false, fmt.Errorf("setting current procurement card: %w", err)
	}

	if !wasWaiting && card.Status == entities.ProcurementStatusAwaitingOpen {
		if err = s.pauseProcurementWork(ctx, key); err != nil {
			return false, err
		}
	}
	if err = s.refreshTenderListProjection(ctx, key); err != nil {
		return false, err
	}
	return previous.Hash == nil || *previous.Hash != hash, nil
}

func (s *Storage) updateFiles(
	ctx context.Context, key entities.ProcurementKey, files []entities.ProcurementFile, changed bool,
) error {

	fileKeys := make([]string, 0, len(files))
	for _, file := range files {
		fileKey := fingerprint([]byte(procurementFileID(file)))
		if err := s.saveFile(ctx, key, fileKey, file, changed); err != nil {
			return err
		}
		fileKeys = append(fileKeys, fileKey)
	}
	db := s.connection(ctx)
	removed, err := db.ExecContext(ctx, `
		UPDATE procurement_file SET active = false
		WHERE (source, external_id) = ($1, $2) AND active AND file_key <> ALL($3::STRING[])
	`, key.Source, key.ExternalID, fileKeys)
	if err != nil {
		return fmt.Errorf("clearing inactive procurement attachments: %w", err)
	}
	removedCount, err := removed.RowsAffected()
	if err != nil {
		return fmt.Errorf("counting removed procurement attachments: %w", err)
	}
	if removedCount > 0 {
		if err = s.setTenderAnalysisPending(ctx, key, true); err != nil {
			return err
		}
	}
	_, err = db.ExecContext(ctx, `
		DELETE FROM procurement_work w WHERE w.source = $1 AND w.external_id = $2
		AND w.stage IN ('attachment', 'attachment_pdf')
		AND NOT EXISTS (SELECT 1 FROM procurement_file f
			WHERE (f.source, f.external_id, f.file_key) = (w.source, w.external_id, w.file_key) AND f.active)
	`, key.Source, key.ExternalID)
	if err != nil {
		return fmt.Errorf("clearing work for removed procurement files: %w", err)
	}

	return nil
}

func (s *Storage) saveFile(
	ctx context.Context, key entities.ProcurementKey, fileKey string, file entities.ProcurementFile, recheck bool,
) error {

	data, err := json.Marshal(file)
	if err != nil {
		return fmt.Errorf("encoding procurement attachment: %w", err)
	}
	db := s.connection(ctx)
	var stored struct {
		File       []byte `db:"file"`
		Active     bool   `db:"active"`
		HasContent bool   `db:"has_content"`
	}
	err = db.GetContext(ctx, &stored, `
		SELECT file, active, content_hash IS NOT NULL AS has_content FROM procurement_file
		WHERE (source, external_id, file_key) = ($1, $2, $3)
	`, key.Source, key.ExternalID, fileKey)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("reading stored procurement attachment: %w", err)
	}
	changed := false
	if err == nil {
		var previous entities.ProcurementFile
		if err = json.Unmarshal(stored.File, &previous); err != nil {
			return fmt.Errorf("decoding stored procurement attachment: %w", err)
		}
		urlChanged := entities.UnsignedProcurementURL(file.URL) != entities.UnsignedProcurementURL(previous.URL)
		changed = !stored.Active || file.Name != previous.Name || urlChanged ||
			!samePublication(file, previous)
	}

	_, err = db.ExecContext(ctx, `
		INSERT INTO procurement_file (source, external_id, file_key, file, active)
		VALUES ($1, $2, $3, $4::JSONB, true)
		ON CONFLICT (source, external_id, file_key) DO UPDATE SET
			file = excluded.file, active = true, last_seen = now(),
			content_hash = CASE WHEN $5 THEN NULL ELSE procurement_file.content_hash END,
			etag = CASE WHEN $5 THEN '' ELSE procurement_file.etag END,
			last_modified = CASE WHEN $5 THEN '' ELSE procurement_file.last_modified END
	`, key.Source, key.ExternalID, fileKey, string(data), changed)
	if err != nil {
		return fmt.Errorf("saving procurement attachment: %w", err)
	}
	if !stored.HasContent || changed {
		if err = s.setTenderAnalysisPending(ctx, key, true); err != nil {
			return err
		}
	}

	if changed {
		if _, err = db.ExecContext(ctx, `
			DELETE FROM procurement_work
			WHERE (source, external_id, stage, file_key) = ($1, $2, 'attachment_pdf', $3)
		`, key.Source, key.ExternalID, fileKey); err != nil {
			return fmt.Errorf("clearing outdated procurement PDF work: %w", err)
		}
	}

	// A card change can trigger a conditional recheck while the current file stays available.
	return s.enqueueWork(ctx, key, entities.ProcurementStageAttachment, fileKey, recheck || changed)
}

func samePublication(a, b entities.ProcurementFile) bool {
	if a.PublishedAt == nil || b.PublishedAt == nil {
		return a.PublishedAt == b.PublishedAt
	}
	return a.PublishedAt.Equal(*b.PublishedAt)
}

//nolint:gocognit // 304 validation and version persistence must share the fenced transaction.
func (s *Storage) SaveProcurementAttachment(
	ctx context.Context, claim entities.ProcurementClaim, file entities.ProcurementAttachment,
) error {

	return s.RunInTx(ctx, func(ctx context.Context) error {
		if err := s.finishWork(ctx, claim); err != nil {
			return err
		}
		db := s.connection(ctx)
		key := claim.Key
		if file.Object == nil {
			var current bool
			err := db.GetContext(ctx, &current, `
				SELECT EXISTS (
					SELECT 1 FROM procurement_file f
					JOIN procurement_file_version v
					  ON (v.source, v.external_id, v.file_key, v.hash) = (f.source, f.external_id, f.file_key, f.content_hash)
					WHERE (f.source, f.external_id, f.file_key) = ($1, $2, $3) AND f.active
				)
			`, key.Source, key.ExternalID, claim.FileKey)
			if err != nil {
				return fmt.Errorf("checking current procurement attachment: %w", err)
			}
			if !current {
				return storage.ErrAttachmentNotModifiedWithoutVersion
			}
			return nil
		}

		data, err := json.Marshal(file.Object)
		if err != nil {
			return fmt.Errorf("encoding procurement attachment object: %w", err)
		}

		var previousContent sql.NullString
		err = db.GetContext(ctx, &previousContent, `
			SELECT content_hash FROM procurement_file
			WHERE (source, external_id, file_key) = ($1, $2, $3) AND active
		`, key.Source, key.ExternalID, claim.FileKey)
		if err != nil {
			return fmt.Errorf("reading current procurement attachment: %w", err)
		}
		_, err = db.ExecContext(ctx, `
			WITH metadata AS (
				SELECT jsonb_strip_nulls(jsonb_build_object(
					'downloadName', nullif($5::JSONB->>'downloadName', ''),
					'mediaType', nullif($5::JSONB->>'mediaType', '')
				)) AS value
			), outdated_pdf AS (
				DELETE FROM procurement_work w USING procurement_file_version v, metadata m
				WHERE (w.source, w.external_id, w.file_key, w.pdf_source_hash) = ($1, $2, $3, $4)
				AND w.stage = 'attachment_pdf'
				AND (v.source, v.external_id, v.file_key, v.hash) = ($1, $2, $3, $4)
				AND (v.object || m.value) IS DISTINCT FROM v.object
				RETURNING w.file_key
			)
			INSERT INTO procurement_file_version (source, external_id, file_key, hash, object)
			VALUES ($1, $2, $3, $4, $5::JSONB)
			ON CONFLICT (source, external_id, file_key, hash) DO UPDATE SET
				last_seen = now(),
				object = procurement_file_version.object || (SELECT value FROM metadata)
		`, key.Source, key.ExternalID, claim.FileKey, file.Object.SHA256, string(data))
		if err != nil {
			return fmt.Errorf("saving procurement attachment version: %w", err)
		}
		_, err = db.ExecContext(ctx, `
			UPDATE procurement_file SET content_hash = $4, etag = $5, last_modified = $6, last_seen = now()
			WHERE (source, external_id, file_key) = ($1, $2, $3) AND active
		`, key.Source, key.ExternalID, claim.FileKey, file.Object.SHA256, file.ETag, file.LastModified)
		if err != nil {
			return fmt.Errorf("setting current procurement attachment: %w", err)
		}
		if !previousContent.Valid || previousContent.String != file.Object.SHA256 {
			if err = s.setTenderAnalysisPending(ctx, key, true); err != nil {
				return err
			}
		}

		return s.enqueueAttachmentPDF(ctx, key, claim.FileKey, file.Object.SHA256)
	})
}
