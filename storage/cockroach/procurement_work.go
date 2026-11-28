package cockroach

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

const taskLease = "2 minutes"

func (s *Storage) enqueueWork(
	ctx context.Context, key entities.ProcurementKey, stage entities.ProcurementStage, file string, reset bool,
) error {

	_, err := s.connection(ctx).ExecContext(ctx, `
		INSERT INTO procurement_work (source, external_id, stage, file_key, retry_at)
		VALUES ($1, $2, $3, $4, now())
		ON CONFLICT (source, external_id, stage, file_key) DO UPDATE SET
			retry_at = now(), lease_token = NULL, lease_until = NULL, attempts = 0, last_error = NULL
		WHERE $5 OR (procurement_work.retry_at IS NULL
			AND (procurement_work.lease_until IS NULL OR procurement_work.lease_until <= now())
			AND (procurement_work.last_error IN ('http_403', 'http_404', 'http_410')
				OR ($3 = 'card' AND EXISTS (SELECT 1 FROM procurement
					WHERE (source, external_id) = ($1, $2) AND status = 'awaiting_open'))))
	`, key.Source, key.ExternalID, string(stage), file, reset)
	if err != nil {
		return fmt.Errorf("enqueuing procurement %s: %w", stage, err)
	}

	return nil
}

func (s *Storage) EnqueueDueProcurementCards(ctx context.Context, source string, now time.Time) error {
	return s.RunInTx(ctx, func(ctx context.Context) error {
		var ids []string
		err := s.connection(ctx).SelectContext(ctx, &ids, `
			UPDATE procurement SET next_refresh = NULL
			WHERE source = $1 AND next_refresh <= $2 AND external_id IN (
				SELECT external_id FROM procurement WHERE source = $1 AND next_refresh <= $2
				ORDER BY next_refresh LIMIT 100
			)
			RETURNING external_id
		`, source, now)
		if err != nil {
			return fmt.Errorf("selecting due procurement cards: %w", err)
		}

		for _, id := range ids {
			key := entities.ProcurementKey{Source: source, ExternalID: id}
			if err = s.enqueueWork(ctx, key, entities.ProcurementStageCard, "", false); err != nil {
				return err
			}
		}

		return nil
	})
}

type workRow struct {
	Source     string `db:"source"`
	ExternalID string `db:"external_id"`
	FileKey    string `db:"file_key"`
	Attempt    int    `db:"attempts"`
}

func (s *Storage) ClaimProcurementWork(
	ctx context.Context, stage entities.ProcurementStage, limit int, sources []string, preferred string,
) ([]entities.ProcurementClaim, error) {

	if stage == entities.ProcurementStageAttachmentPDF {
		return s.claimAttachmentPDF(ctx, limit, sources)
	}
	if len(sources) == 0 || limit < 1 {
		return nil, nil
	}
	token := rand.Text()
	var claims []entities.ProcurementClaim
	err := s.RunInTx(ctx, func(ctx context.Context) error {
		claims = claims[:0]

		var rows []workRow
		if slices.Contains(sources, preferred) {
			var err error
			rows, err = s.leaseProcurementWork(ctx, stage, limit, token, []string{preferred})
			if err != nil {
				return err
			}
		}
		if len(rows) < limit {
			fallback, err := s.leaseProcurementWork(ctx, stage, limit-len(rows), token, sources)
			if err != nil {
				return err
			}
			rows = append(rows, fallback...)
		}

		for _, row := range rows {
			claim := entities.ProcurementClaim{
				Key:   entities.ProcurementKey{Source: row.Source, ExternalID: row.ExternalID},
				Stage: stage, Token: token, Attempt: row.Attempt, FileKey: row.FileKey,
			}
			if err := s.loadClaim(ctx, &claim); err != nil {
				return err
			}
			claims = append(claims, claim)
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	return claims, nil
}

func (s *Storage) leaseProcurementWork(
	ctx context.Context, stage entities.ProcurementStage, limit int, token string, sources []string,
) ([]workRow, error) {

	var rows []workRow
	err := s.connection(ctx).SelectContext(ctx, &rows, `
		WITH due AS (
			SELECT w.source, w.external_id, w.file_key
			FROM procurement_work w
			WHERE w.stage = $1 AND w.retry_at <= now() AND w.source = ANY($5::STRING[])
			AND (w.lease_until IS NULL OR w.lease_until <= now())
			AND (w.stage = 'card' OR EXISTS (
				SELECT 1 FROM procurement_file f
				JOIN procurement p ON (p.source, p.external_id) = (f.source, f.external_id)
				WHERE (f.source, f.external_id, f.file_key) = (w.source, w.external_id, w.file_key)
				AND f.active AND p.status <> 'awaiting_open'
			))
			ORDER BY w.retry_at, w.source, w.external_id, w.file_key
			LIMIT $2
		)
		UPDATE procurement_work w SET lease_token = $3, lease_until = now() + $4::INTERVAL,
			attempts = attempts + 1
		FROM due
		WHERE (w.source, w.external_id, w.file_key) = (due.source, due.external_id, due.file_key) AND w.stage = $1
		RETURNING w.source, w.external_id, w.file_key, w.attempts
	`, string(stage), limit, token, taskLease, sources)
	if err != nil {
		return nil, fmt.Errorf("claiming procurement work: %w", err)
	}
	return rows, nil
}

func (s *Storage) loadClaim(ctx context.Context, claim *entities.ProcurementClaim) error {
	db := s.connection(ctx)
	if claim.Stage == entities.ProcurementStageCard {
		var row struct {
			Summary []byte
			Status  entities.ProcurementStatus
		}
		err := db.GetContext(
			ctx, &row, "SELECT summary, status FROM procurement WHERE source = $1 AND external_id = $2",
			claim.Key.Source, claim.Key.ExternalID,
		)
		if err != nil {
			return fmt.Errorf("loading procurement summary: %w", err)
		}

		var summary entities.ProcurementSummary
		if err = json.Unmarshal(row.Summary, &summary); err != nil {
			return fmt.Errorf("decoding stored procurement summary: %w", err)
		}
		claim.URL, claim.CardURL = summary.URL, summary.CardURL
		claim.Summary, claim.CurrentStatus = summary, row.Status

		return nil
	}

	var row struct {
		File         []byte `db:"file"`
		ETag         string `db:"etag"`
		LastModified string `db:"last_modified"`
	}
	err := db.GetContext(ctx, &row, `
		SELECT f.file,
			CASE WHEN v.hash IS NOT NULL THEN f.etag ELSE '' END AS etag,
			CASE WHEN v.hash IS NOT NULL THEN f.last_modified ELSE '' END AS last_modified
		FROM procurement_file f
		LEFT JOIN procurement_file_version v
		  ON (v.source, v.external_id, v.file_key, v.hash) = (f.source, f.external_id, f.file_key, f.content_hash)
		WHERE (f.source, f.external_id, f.file_key) = ($1, $2, $3)
	`, claim.Key.Source, claim.Key.ExternalID, claim.FileKey)
	if err != nil {
		return fmt.Errorf("loading procurement attachment: %w", err)
	}
	if err = json.Unmarshal(row.File, &claim.File); err != nil {
		return fmt.Errorf("decoding stored procurement attachment: %w", err)
	}
	claim.ETag, claim.LastModified = row.ETag, row.LastModified

	return nil
}

func (s *Storage) finishWork(ctx context.Context, claim entities.ProcurementClaim) error {
	result, err := s.connection(ctx).ExecContext(ctx, `
		DELETE FROM procurement_work
		WHERE (source, external_id, stage, file_key) = ($1, $2, $3, $4)
		AND lease_token = $5 AND lease_until > now()
		AND ($3 = 'card' OR EXISTS (
			SELECT 1 FROM procurement p
			WHERE (p.source,p.external_id) = ($1,$2) AND p.status <> 'awaiting_open'
		))
	`, claim.Key.Source, claim.Key.ExternalID, string(claim.Stage), claim.FileKey, claim.Token)

	return requireLease(result, err, "finishing procurement work")
}

func (s *Storage) FailProcurementWork(
	ctx context.Context, claim entities.ProcurementClaim, failure entities.ProcurementWorkFailure,
) error {

	if claim.Stage == entities.ProcurementStageAttachmentPDF {
		return s.failAttachmentPDF(ctx, claim, failure)
	}
	return s.failMarketplaceWork(ctx, claim, failure)
}

func (s *Storage) failMarketplaceWork(
	ctx context.Context, claim entities.ProcurementClaim, failure entities.ProcurementWorkFailure,
) error {

	return s.RunInTx(ctx, func(ctx context.Context) error {
		result, err := s.connection(ctx).ExecContext(ctx, `
			UPDATE procurement_work SET lease_token = NULL, lease_until = NULL, retry_at = $6, last_error = $7
			WHERE (source, external_id, stage, file_key) = ($1, $2, $3, $4)
			AND lease_token = $5 AND lease_until > now()
			AND ($3 = 'card' OR EXISTS (
			SELECT 1 FROM procurement p
			WHERE (p.source,p.external_id) = ($1,$2) AND p.status <> 'awaiting_open'
		))
		`, claim.Key.Source, claim.Key.ExternalID, string(claim.Stage), claim.FileKey, claim.Token,
			failure.RetryAt, failure.Reason)
		if err = requireLease(result, err, "recording procurement failure"); err != nil {
			return err
		}
		if failure.RetryAt == nil {
			changed, changeErr := s.procurementFailureChangesAnalysis(ctx, claim)
			if changeErr != nil {
				return changeErr
			}
			if changed {
				err = s.setTenderAnalysisPending(ctx, claim.Key, true)
			}
			if err != nil {
				return err
			}
		}

		for _, object := range failure.Raw {
			if err = s.saveRaw(ctx, claim.Key, string(claim.Stage)+"_error", object); err != nil {
				return err
			}
		}
		if failure.RefreshCard {
			return s.enqueueWork(ctx, claim.Key, entities.ProcurementStageCard, "", false)
		}

		return nil
	})
}

func (s *Storage) procurementFailureChangesAnalysis(
	ctx context.Context,
	claim entities.ProcurementClaim,
) (bool, error) {

	var changed bool
	var err error
	switch claim.Stage {
	case entities.ProcurementStageCard:
		err = s.connection(ctx).GetContext(ctx, &changed, `
			SELECT card_hash IS NULL OR card_hash = '' FROM procurement
			WHERE (source, external_id) = ($1, $2)
		`, claim.Key.Source, claim.Key.ExternalID)
	case entities.ProcurementStageAttachment:
		err = s.connection(ctx).GetContext(ctx, &changed, `
			SELECT content_hash IS NULL OR content_hash = '' FROM procurement_file
			WHERE (source, external_id, file_key) = ($1, $2, $3) AND active
		`, claim.Key.Source, claim.Key.ExternalID, claim.FileKey)
	case entities.ProcurementStageQualification, entities.ProcurementStageAttachmentPDF:
		return false, nil
	default:
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("checking procurement failure analysis impact: %w", err)
	}
	return changed, nil
}

func (s *Storage) ProcurementBacklog(ctx context.Context) ([]entities.ProcurementBacklog, error) {
	var rows []entities.ProcurementBacklog
	err := s.connection(ctx).SelectContext(ctx, &rows, `
		SELECT source, stage, count(*) AS pending
		FROM procurement_work WHERE retry_at IS NOT NULL
		GROUP BY source, stage
	`)
	if err != nil {
		return nil, fmt.Errorf("reading procurement backlog: %w", err)
	}

	return rows, nil
}

func (s *Storage) pauseProcurementWork(ctx context.Context, key entities.ProcurementKey) error {
	for _, query := range []string{
		`UPDATE procurement_work SET lease_token=NULL, lease_until=NULL,
			attempts=CASE WHEN lease_until>now() THEN greatest(0,attempts-1) ELSE attempts END
			WHERE (source, external_id)=($1,$2) AND stage='attachment' AND lease_token IS NOT NULL`,
		`UPDATE procurement_qualification SET lease_token=NULL, lease_until=NULL,
			attempts=CASE WHEN lease_until>now() THEN greatest(0,attempts-1) ELSE attempts END
			WHERE (source, external_id)=($1,$2) AND lease_token IS NOT NULL`,
		`UPDATE procurement_match_work SET token='', lease_until=now(),
			attempts=CASE WHEN lease_until>now() THEN greatest(0,attempts-1) ELSE attempts END
			WHERE (source, external_id)=($1,$2) AND token<>''`,
	} {
		if _, err := s.connection(ctx).ExecContext(ctx, query, key.Source, key.ExternalID); err != nil {
			return fmt.Errorf("pausing procurement work: %w", err)
		}
	}
	return nil
}
