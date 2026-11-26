package cockroach

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

func (s *Storage) SaveProcurementCard(
	ctx context.Context, claim entities.ProcurementClaim, card entities.ProcurementCard,
) error {

	version, data, encodeErr := encodeCard(card)
	if encodeErr != nil {
		return encodeErr
	}

	return s.RunInTx(ctx, func(ctx context.Context) error {
		if err := s.finishWork(ctx, claim); err != nil {
			return err
		}

		changed, err := s.saveCardVersion(ctx, claim.Key, card, version, data)
		if err != nil {
			return err
		}

		for _, object := range card.Raw {
			if err = s.saveRaw(ctx, claim.Key, "card", object); err != nil {
				return err
			}
		}
		if card.AttachmentsComplete {
			return s.updateFiles(ctx, claim.Key, card.Files, changed)
		}

		return nil
	})
}

func encodeCard(card entities.ProcurementCard) (string, []byte, error) {
	version := card
	version.UpdatedAt = nil
	version.Files = slices.Clone(card.Files)
	for i := range version.Files {
		version.Files[i].URL = unsignedURL(version.Files[i].URL)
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

func unsignedURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	values := u.Query()
	for key := range values {
		normalized := strings.ToLower(key)
		switch {
		case strings.HasPrefix(normalized, "x-amz-"),
			strings.HasPrefix(normalized, "x-goog-"),
			normalized == "signature", normalized == "expires", normalized == "token":
			values.Del(key)
		}
	}
	u.RawQuery = values.Encode()
	u.Fragment = ""

	return u.String()
}

func (s *Storage) saveCardVersion(
	ctx context.Context, key entities.ProcurementKey, card entities.ProcurementCard, hash string, payload []byte,
) (bool, error) {

	db := s.connection(ctx)
	var previous *string
	err := db.GetContext(ctx, &previous, "SELECT card_hash FROM procurement WHERE source = $1 AND external_id = $2",
		key.Source, key.ExternalID)
	if err != nil {
		return false, fmt.Errorf("reading procurement card version: %w", err)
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
		UPDATE procurement SET card_hash = $3, next_refresh = $4, status = $5, last_seen = now()
		WHERE source = $1 AND external_id = $2
	`, key.Source, key.ExternalID, hash, card.RefreshAt, card.Status)
	if err != nil {
		return false, fmt.Errorf("setting current procurement card: %w", err)
	}

	return previous == nil || *previous != hash, nil
}

func (s *Storage) updateFiles(
	ctx context.Context, key entities.ProcurementKey, files []entities.ProcurementFile, changed bool,
) error {

	db := s.connection(ctx)
	_, err := db.ExecContext(ctx, "UPDATE procurement_file SET active = false WHERE source = $1 AND external_id = $2",
		key.Source, key.ExternalID)
	if err != nil {
		return fmt.Errorf("clearing inactive procurement attachments: %w", err)
	}
	for _, file := range files {
		if err = s.saveFile(ctx, key, file, changed); err != nil {
			return err
		}
	}
	_, err = db.ExecContext(ctx, `
		DELETE FROM procurement_work w WHERE w.source = $1 AND w.external_id = $2 AND w.stage = 'attachment'
		AND NOT EXISTS (SELECT 1 FROM procurement_file f
			WHERE (f.source, f.external_id, f.file_key) = (w.source, w.external_id, w.file_key) AND f.active)
	`, key.Source, key.ExternalID)
	if err != nil {
		return fmt.Errorf("clearing work for removed procurement files: %w", err)
	}

	return nil
}

func (s *Storage) saveFile(
	ctx context.Context, key entities.ProcurementKey, file entities.ProcurementFile, reset bool,
) error {

	identity := file.ID
	if identity == "" {
		identity = unsignedURL(file.URL)
	}
	fileKey := fingerprint([]byte(file.LotID + "\x00" + identity))
	data, err := json.Marshal(file)
	if err != nil {
		return fmt.Errorf("encoding procurement attachment: %w", err)
	}
	_, err = s.connection(ctx).ExecContext(ctx, `
		INSERT INTO procurement_file (source, external_id, file_key, file, active)
		VALUES ($1, $2, $3, $4::JSONB, true)
		ON CONFLICT (source, external_id, file_key) DO UPDATE SET
			file = excluded.file, active = true, last_seen = now(),
			etag = CASE WHEN $5 THEN '' ELSE procurement_file.etag END,
			last_modified = CASE WHEN $5 THEN '' ELSE procurement_file.last_modified END
	`, key.Source, key.ExternalID, fileKey, string(data), reset)
	if err != nil {
		return fmt.Errorf("saving procurement attachment: %w", err)
	}

	return s.enqueueWork(ctx, key, entities.ProcurementStageAttachment, fileKey, reset)
}

func (s *Storage) SaveProcurementAttachment(
	ctx context.Context, claim entities.ProcurementClaim, file entities.ProcurementAttachment,
) error {

	return s.RunInTx(ctx, func(ctx context.Context) error {
		if err := s.finishWork(ctx, claim); err != nil {
			return err
		}
		if file.Object == nil {
			return nil
		}

		data, err := json.Marshal(file.Object)
		if err != nil {
			return fmt.Errorf("encoding procurement attachment object: %w", err)
		}

		db := s.connection(ctx)
		key := claim.Key
		_, err = db.ExecContext(ctx, `
			INSERT INTO procurement_file_version (source, external_id, file_key, hash, object)
			VALUES ($1, $2, $3, $4, $5::JSONB)
			ON CONFLICT (source, external_id, file_key, hash) DO UPDATE SET last_seen = now()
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

		return nil
	})
}
