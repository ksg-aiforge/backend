package cockroach

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/storage"
)

func (s *Storage) MatchingCandidates(
	ctx context.Context,
	after entities.ProcurementKey,
	limit int,
) ([]entities.ProcurementKey, error) {

	var rows []qualificationKey
	err := s.connection(ctx).
		SelectContext(ctx, &rows, `
			SELECT q.source,q.external_id FROM procurement_qualification q
			JOIN procurement p USING (source,external_id)
			WHERE p.status <> 'awaiting_open' AND (q.source,q.external_id)>($1,$2)
			ORDER BY q.source,q.external_id LIMIT $3
		`, after.Source, after.ExternalID, limit)
	out := make([]entities.ProcurementKey, len(rows))
	for i, r := range rows {
		out[i] = r.domain()
	}
	return out, err
}
func (s *Storage) ScheduleMatch(ctx context.Context, k entities.MatchKey) error {
	return s.RunInTx(ctx, func(ctx context.Context) error {
		db := s.connection(ctx)
		if _, err := db.ExecContext(
			ctx,
			`DELETE FROM procurement_match WHERE source=$1 AND external_id=$2 AND lot=$3 AND version<>$4`,
			k.Source,
			k.ExternalID,
			k.Lot,
			k.Version,
		); err != nil {
			return err
		}
		if _, err := db.ExecContext(
			ctx,
			`INSERT INTO procurement_match (source, external_id, lot, version, scope) VALUES($1,$2,$3,$4,$5) ON CONFLICT DO NOTHING`,
			k.Source,
			k.ExternalID,
			k.Lot,
			k.Version,
			k.Scope,
		); err != nil {
			return err
		}
		_, err := db.ExecContext(
			ctx,
			`INSERT INTO procurement_match_work(source,external_id,lot,unit,input) VALUES($1,$2,$3,'','{}') ON CONFLICT DO NOTHING`,
			k.Source,
			k.ExternalID,
			k.Lot,
		)
		return err
	})
}
func (s *Storage) PruneMatches(ctx context.Context, k entities.ProcurementKey, keep []string) error {
	if keep == nil {
		keep = []string{}
	}
	_, err := s.connection(ctx).
		ExecContext(ctx, `
			DELETE FROM procurement_match WHERE source=$1 AND external_id=$2 AND NOT (lot=ANY($3::STRING[]))
			AND NOT EXISTS (SELECT 1 FROM procurement WHERE (source,external_id)=($1,$2) AND status='awaiting_open')
		`, k.Source, k.ExternalID, keep)
	return err
}
func (s *Storage) ClaimMatch(ctx context.Context, scope string, lease time.Duration) (*entities.MatchClaim, error) {
	token := rand.Text()
	var result *entities.MatchClaim
	err := s.RunInTx(ctx, func(ctx context.Context) error {
		result = nil
		var r struct {
			Source, Lot, Unit, Version string
			External                   string `db:"external_id"`
			Input                      []byte
			Until                      time.Time `db:"lease_until"`
			Attempts                   int
		}
		err := s.connection(ctx).GetContext(ctx, &r, `WITH due AS (
 SELECT w.source,w.external_id,w.lot,w.unit,m.version FROM procurement_match_work w JOIN procurement_match m USING(source,external_id,lot)
  WHERE m.scope=$3 AND NOT w.done AND w.retry_at<=now() AND w.lease_until<=now()
 AND NOT EXISTS (SELECT 1 FROM procurement p
     WHERE (p.source,p.external_id)=(w.source,w.external_id) AND p.status='awaiting_open')
 ORDER BY w.retry_at,w.source,w.external_id,w.lot,w.unit LIMIT 1)
 UPDATE procurement_match_work AS w SET token=$1,lease_until=now()+$2::INTERVAL,attempts=w.attempts+1 FROM due
 WHERE (w.source,w.external_id,w.lot,w.unit)=(due.source,due.external_id,due.lot,due.unit)
 RETURNING w.source,w.external_id,w.lot,w.unit,due.version,w.input,w.lease_until,w.attempts`, token, lease.String(), scope)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		result = &entities.MatchClaim{
			MatchKey: entities.MatchKey{
				ProcurementKey: entities.ProcurementKey{Source: r.Source, ExternalID: r.External},
				Lot:            r.Lot, Scope: scope,
				Version: r.Version,
			},
			Unit:     r.Unit,
			Token:    token,
			Until:    r.Until,
			Input:    r.Input,
			Attempts: r.Attempts,
		}
		return nil
	})
	return result, err
}
func (s *Storage) checkMatch(ctx context.Context, c entities.MatchClaim) error {
	var one int
	err := s.connection(ctx).
		GetContext(ctx, &one, `SELECT 1 FROM procurement_match_work w JOIN procurement_match m USING(source,external_id,lot)
 WHERE w.source=$1 AND w.external_id=$2 AND w.lot=$3 AND w.unit=$4 AND w.token=$5 AND w.lease_until>now() AND NOT w.done AND m.version=$6
 AND NOT EXISTS (SELECT 1 FROM procurement p
     WHERE (p.source,p.external_id)=(w.source,w.external_id) AND p.status='awaiting_open')
 FOR UPDATE`,
			c.Source, c.ExternalID, c.Lot, c.Unit, c.Token, c.Version)
	if errors.Is(err, sql.ErrNoRows) {
		return storage.ErrStaleLease
	}
	return err
}

func (s *Storage) CompleteMatch(
	ctx context.Context,
	c entities.MatchClaim,
	out json.RawMessage,
	children []entities.MatchUnit,
) error {

	return s.RunInTx(ctx, func(ctx context.Context) error {
		if err := s.checkMatch(ctx, c); err != nil {
			return err
		}
		for _, child := range children {
			if child.ID == "" {
				return errors.New("missing matching row ID")
			}
			if _, err := s.connection(ctx).
				ExecContext(ctx, `INSERT INTO procurement_match_work(source,external_id,lot,unit,input) VALUES($1,$2,$3,$4,$5::JSONB)`, c.Source, c.ExternalID, c.Lot, child.ID, string(child.Input)); err != nil {
				return err
			}
		}
		_, err := s.connection(ctx).
			ExecContext(ctx, `UPDATE procurement_match_work SET output=$5::JSONB,done=true,reason='',token='',lease_until=now() WHERE source=$1 AND external_id=$2 AND lot=$3 AND unit=$4`, c.Source, c.ExternalID, c.Lot, c.Unit, string(out))
		return err
	})
}

func (s *Storage) FailMatch(
	ctx context.Context,
	c entities.MatchClaim,
	reason string,
	retry bool,
	delay time.Duration,
) error {

	return s.RunInTx(ctx, func(ctx context.Context) error {
		if err := s.checkMatch(ctx, c); err != nil {
			return err
		}
		_, err := s.connection(ctx).
			ExecContext(ctx, `UPDATE procurement_match_work SET reason=$5,done=$6,retry_at=now()+$7::INTERVAL,token='',lease_until=now() WHERE source=$1 AND external_id=$2 AND lot=$3 AND unit=$4`, c.Source, c.ExternalID, c.Lot, c.Unit, reason, !retry, delay.String())
		return err
	})
}

func (s *Storage) ReserveCall(ctx context.Context, c entities.MatchClaim, key string) (json.RawMessage, int, error) {
	var raw []byte
	var n int
	err := s.RunInTx(ctx, func(ctx context.Context) error {
		raw = nil
		n = 0
		if err := s.checkMatch(ctx, c); err != nil {
			return err
		}
		db := s.connection(ctx)
		var row struct {
			Attempts int
			Response []byte
		}
		err := db.GetContext(
			ctx,
			&row,
			`SELECT attempts,response FROM procurement_match_call WHERE source=$1 AND external_id=$2 AND lot=$3 AND unit=$4 AND call_key=$5`,
			c.Source,
			c.ExternalID,
			c.Lot,
			c.Unit,
			key,
		)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		raw, n = row.Response, row.Attempts
		if raw != nil {
			return nil
		}
		if n >= 3 {
			return storage.ErrMatchingCallExhausted
		}
		n++
		_, err = db.ExecContext(
			ctx,
			`INSERT INTO procurement_match_call(source,external_id,lot,unit,call_key,attempts) VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT(source,external_id,lot,unit,call_key) DO UPDATE SET attempts=excluded.attempts`,
			c.Source,
			c.ExternalID,
			c.Lot,
			c.Unit,
			key,
			n,
		)
		return err
	})
	return raw, n, err
}
func (s *Storage) SaveCall(ctx context.Context, c entities.MatchClaim, key string, b json.RawMessage) error {
	return s.RunInTx(ctx, func(ctx context.Context) error {
		if err := s.checkMatch(ctx, c); err != nil {
			return err
		}
		r, err := s.connection(ctx).
			ExecContext(ctx, `UPDATE procurement_match_call SET response=$6::JSONB WHERE source=$1 AND external_id=$2 AND lot=$3 AND unit=$4 AND call_key=$5`, c.Source, c.ExternalID, c.Lot, c.Unit, key, string(b))
		if err != nil {
			return err
		}
		n, err := r.RowsAffected()
		if n != 1 {
			return errors.New("saving unreserved matching call")
		}
		return err
	})
}
func (s *Storage) MatchRows(ctx context.Context, k entities.MatchKey) ([]entities.MatchState, error) {
	var rows []entities.MatchState
	err := s.connection(ctx).
		SelectContext(ctx, &rows, `SELECT w.unit,w.input,coalesce(w.output,'null'::JSONB) AS output,w.reason,w.done,w.lease_until AS recorded_at FROM procurement_match_work w JOIN procurement_match m USING(source,external_id,lot)
 WHERE w.source=$1 AND w.external_id=$2 AND w.lot=$3 AND m.version=$4 ORDER BY w.unit`, k.Source, k.ExternalID, k.Lot, k.Version)
	return rows, err
}
