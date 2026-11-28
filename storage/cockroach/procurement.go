package cockroach

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/storage"
)

const pollLease = "2 minutes"

type pollRow struct {
	FirstCompleted   bool       `db:"first_completed"`
	CompletedThrough *time.Time `db:"completed_through"`
	Mode             string     `db:"poll_mode"`
	Started          time.Time  `db:"poll_started"`
	Cursor           string     `db:"next_cursor"`
}

func (s *Storage) BeginProcurementPoll(
	ctx context.Context, source string, requested entities.ProcurementPollMode,
) (entities.ProcurementPoll, error) {

	token := rand.Text()
	var state pollRow
	err := s.RunInTx(ctx, func(ctx context.Context) error {
		db := s.connection(ctx)
		state = pollRow{}

		_, err := db.ExecContext(
			ctx,
			"INSERT INTO procurement_source_state (source) VALUES ($1) ON CONFLICT DO NOTHING",
			source,
		)
		if err != nil {
			return fmt.Errorf("initializing source state: %w", err)
		}

		err = db.GetContext(ctx, &state, `
			UPDATE procurement_source_state SET
				lease_token = $2, lease_until = now() + $3::INTERVAL,
				poll_mode = CASE WHEN first_completed THEN $4 ELSE 'bootstrap' END,
				poll_started = CASE
					WHEN poll_started IS NOT NULL AND poll_mode = CASE WHEN first_completed THEN $4 ELSE 'bootstrap' END
					THEN poll_started ELSE now() END,
				next_cursor = CASE WHEN poll_mode = CASE WHEN first_completed THEN $4 ELSE 'bootstrap' END
					THEN COALESCE(next_cursor, '') ELSE '' END
			WHERE source = $1 AND (lease_until IS NULL OR lease_until <= now())
			RETURNING first_completed, completed_through, poll_mode, poll_started, next_cursor
		`, source, token, pollLease, string(requested))
		if errors.Is(err, sql.ErrNoRows) {
			return storage.ErrPollActive
		}
		if err != nil {
			return fmt.Errorf("acquiring source lease: %w", err)
		}

		return nil
	})
	if err != nil {
		return entities.ProcurementPoll{}, err
	}

	return entities.ProcurementPoll{
		Source: source, Token: token, Mode: entities.ProcurementPollMode(state.Mode),
		StartedAt: state.Started, CompletedThrough: state.CompletedThrough, Cursor: state.Cursor,
	}, nil
}

func (s *Storage) RenewProcurementPoll(ctx context.Context, poll entities.ProcurementPoll) error {
	result, err := s.connection(ctx).ExecContext(ctx, `
		UPDATE procurement_source_state SET lease_until = now() + $3::INTERVAL
		WHERE source = $1 AND lease_token = $2 AND lease_until > now()
	`, poll.Source, poll.Token, pollLease)
	return requireLease(result, err, "renewing source lease")
}

func (s *Storage) SaveProcurementListPage(
	ctx context.Context, poll entities.ProcurementPoll, page entities.ProcurementListObservation,
) error {

	return s.RunInTx(ctx, func(ctx context.Context) error {
		db := s.connection(ctx)
		var active bool
		if err := db.GetContext(ctx, &active, `
			SELECT EXISTS (SELECT 1 FROM procurement_source_state
			WHERE source = $1 AND lease_token = $2 AND lease_until > now())
		`, poll.Source, poll.Token); err != nil {
			return fmt.Errorf("checking source lease: %w", err)
		}
		if !active {
			return storage.ErrStaleLease
		}

		for _, summary := range page.Records {
			if err := s.saveSummary(ctx, summary, page.PublishedSince); err != nil {
				return err
			}
		}

		if page.Raw != nil {
			if err := s.saveRaw(ctx, entities.ProcurementKey{Source: poll.Source}, "list", *page.Raw); err != nil {
				return err
			}
		}

		// Fence the page without holding the source state lock while saving its records.
		result, err := db.ExecContext(ctx, `
			UPDATE procurement_source_state SET next_cursor = $3, lease_until = now() + $4::INTERVAL
			WHERE source = $1 AND lease_token = $2 AND lease_until > now()
		`, poll.Source, poll.Token, page.NextCursor, pollLease)
		return requireLease(result, err, "saving source cursor")
	})
}

func (s *Storage) FinishProcurementPoll(
	ctx context.Context, poll entities.ProcurementPoll, outcome entities.ProcurementPollResult,
) error {

	result, err := s.connection(ctx).ExecContext(ctx, `
		UPDATE procurement_source_state SET
			first_completed = first_completed OR $3,
			completed_through = CASE WHEN $3 AND poll_mode != 'reconcile'
				THEN GREATEST(completed_through, poll_started) ELSE completed_through END,
			poll_started = CASE WHEN $3 THEN NULL ELSE poll_started END,
			next_cursor = CASE WHEN $3 THEN NULL ELSE next_cursor END,
			last_reconciled_at = CASE WHEN $3 AND poll_mode = 'reconcile'
				THEN now() ELSE last_reconciled_at END,
			last_poll_error = CASE WHEN $5 THEN last_poll_error ELSE $4 END,
			lease_token = NULL, lease_until = NULL
		WHERE source = $1 AND lease_token = $2 AND lease_until > now()
	`, poll.Source, poll.Token, outcome.Complete, outcome.ErrorCode, outcome.Interrupted)

	return requireLease(result, err, "completing source poll")
}

func requireLease(result sql.Result, err error, operation string) error {
	if err != nil {
		return fmt.Errorf("%s: %w", operation, err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("counting affected lease rows: %w", err)
	}
	if affected != 1 {
		return storage.ErrStaleLease
	}

	return nil
}

func (s *Storage) saveSummary(
	ctx context.Context,
	summary entities.ProcurementSummary,
	publishedSince time.Time,
) error {

	data, err := json.Marshal(summary)
	if err != nil {
		return fmt.Errorf("encoding procurement summary: %w", err)
	}

	db := s.connection(ctx)
	dbKey := summary.Key
	allowNew := summary.Status != entities.ProcurementStatusClosed &&
		(publishedSince.IsZero() || summary.PublishedAt != nil && !summary.PublishedAt.Before(publishedSince))
	result, err := db.ExecContext(ctx, `
		INSERT INTO procurement (source, external_id, number, summary, status, analysis_pending)
		SELECT $1, $2, $3, COALESCE((
			SELECT jsonb_build_object('publishedAt', summary->'publishedAt')
			FROM procurement WHERE source = $1 AND external_id = $2
			AND summary ? 'publishedAt' AND NOT ($4::JSONB ? 'publishedAt')
		), '{}'::JSONB) || $4::JSONB, $5, true
		WHERE $6 OR EXISTS (SELECT 1 FROM procurement WHERE source = $1 AND external_id = $2)
		ON CONFLICT (source, external_id) DO UPDATE SET
			qualification_summary = coalesce(procurement.qualification_summary,
				jsonb_build_object('observed', procurement.summary, 'fingerprint', procurement.summary)),
			summary = excluded.summary, number = excluded.number, last_seen = now(),
			analysis_pending = CASE
				WHEN (procurement.summary - 'updatedAt') IS DISTINCT FROM (excluded.summary - 'updatedAt')
				THEN true ELSE procurement.analysis_pending END
		WHERE procurement.summary IS DISTINCT FROM excluded.summary
	`, dbKey.Source, dbKey.ExternalID, summary.Number, string(data), string(summary.Status), allowNew)
	if err != nil {
		return fmt.Errorf("saving discovered procurement: %w", err)
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("counting changed procurements: %w", err)
	}
	if rows == 1 {
		if err = s.saveTenderListSummaryUnit(ctx, summary); err != nil {
			return err
		}
		return s.enqueueWork(ctx, dbKey, entities.ProcurementStageCard, "", true)
	}
	_, err = db.ExecContext(ctx, "UPDATE procurement SET last_seen = now() WHERE source = $1 AND external_id = $2",
		dbKey.Source, dbKey.ExternalID)
	if err != nil {
		return fmt.Errorf("recording procurement observation time: %w", err)
	}
	if err = s.saveTenderListSummaryUnit(ctx, summary); err != nil {
		return err
	}

	_, err = db.ExecContext(ctx, `
		UPDATE procurement_work SET retry_at = now(), attempts = 0, last_error = NULL
		WHERE (source, external_id, stage, file_key) = ($1, $2, 'card', '')
		AND retry_at IS NULL AND last_error IN ('http_403', 'http_404', 'http_410')
	`, dbKey.Source, dbKey.ExternalID)
	if err != nil {
		return fmt.Errorf("reviving unavailable procurement card: %w", err)
	}

	return nil
}

func (s *Storage) saveRaw(
	ctx context.Context, key entities.ProcurementKey, stage string, object entities.ProcurementObject,
) error {

	data, err := json.Marshal(object)
	if err != nil {
		return fmt.Errorf("encoding procurement object metadata: %w", err)
	}
	_, err = s.connection(ctx).ExecContext(ctx, `
		INSERT INTO procurement_observation (source, external_id, stage, sha256, object)
		VALUES ($1, $2, $3, $4, $5::JSONB)
		ON CONFLICT (source, external_id, stage, sha256) DO UPDATE SET last_seen = now()
	`, key.Source, key.ExternalID, stage, object.SHA256, string(data))
	if err != nil {
		return fmt.Errorf("saving procurement source response: %w", err)
	}

	return nil
}

func fingerprint(data []byte) string {
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

func (s *Storage) setTenderAnalysisPending(
	ctx context.Context,
	key entities.ProcurementKey,
	pending bool,
) error {

	if err := s.writeTenderAnalysisPending(ctx, key, pending); err != nil {
		return err
	}
	return s.refreshTenderListProjection(ctx, key)
}

func (s *Storage) writeTenderAnalysisPending(ctx context.Context, key entities.ProcurementKey, pending bool) error {
	_, err := s.connection(ctx).ExecContext(ctx, `
		UPDATE procurement SET analysis_pending = $3
		WHERE (source, external_id) = ($1, $2) AND analysis_pending IS DISTINCT FROM $3
	`, key.Source, key.ExternalID, pending)
	if err != nil {
		return fmt.Errorf("setting tender analysis state: %w", err)
	}
	return nil
}

func (s *Storage) ProcurementReconciliationDue(ctx context.Context, source string, cutoff time.Time) (bool, error) {
	var due bool
	err := s.connection(ctx).GetContext(ctx, &due, `
		SELECT EXISTS (
			SELECT 1 FROM procurement_source_state
			WHERE source = $1 AND first_completed AND (last_reconciled_at IS NULL OR last_reconciled_at <= $2)
		)
	`, source, cutoff)
	if err != nil {
		return false, fmt.Errorf("checking when procurement reconciliation is due: %w", err)
	}

	return due, nil
}
