//nolint:goconst // Stored qualification state strings intentionally match persisted values.
package cockroach

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/storage"
)

type qualificationKey struct {
	Source     string `db:"source"`
	ExternalID string `db:"external_id"`
}

func (k qualificationKey) domain() entities.ProcurementKey {
	return entities.ProcurementKey{Source: k.Source, ExternalID: k.ExternalID}
}

//nolint:gocognit // Cursor reconciliation keeps exact legacy and scheduling transitions in one transaction.
func (s *Storage) ScheduleQualification(ctx context.Context, version string, limit int) error {
	if limit <= 0 {
		return errors.New("qualification page size must be positive")
	}
	return s.RunInTx(ctx, func(ctx context.Context) error {
		db := s.connection(ctx)
		var cursor qualificationKey
		if err := db.GetContext(ctx, &cursor, `
			SELECT source, external_id FROM procurement_qualification_cursor WHERE singleton FOR UPDATE
		`); err != nil {
			return fmt.Errorf("reading qualification cursor: %w", err)
		}
		var keys []struct {
			qualificationKey

			TechSpecReady bool `db:"tech_spec_ready"`
		}
		if err := db.SelectContext(ctx, &keys, `
			SELECT source, external_id,
				coalesce(qualification_summary->'read' ? 'techSpecLots', false) AS tech_spec_ready
			FROM procurement
			WHERE status <> 'awaiting_open' AND (source, external_id) > ($1, $2)
			ORDER BY source, external_id LIMIT $3
		`, cursor.Source, cursor.ExternalID, limit); err != nil {
			return fmt.Errorf("listing qualification candidates: %w", err)
		}
		for _, key := range keys {
			input, err := s.qualificationInput(ctx, key.domain(), version)
			if err != nil {
				return err
			}
			if !key.TechSpecReady && input.CardVersion != "" {
				if err = s.saveTenderListSnapshot(ctx, input.Key, input.Card, input.Documents); err != nil {
					return err
				}
			}
			current, err := s.qualificationResultCurrent(ctx, input)
			if err != nil {
				return err
			}
			if current {
				if err = s.setTenderAnalysisPending(ctx, input.Key, false); err != nil {
					return err
				}
				continue
			}
			if input.WaitingForImport() {
				if err = s.scheduleQualificationInput(ctx, input); err != nil {
					return err
				}
				continue
			}
			if err = s.setTenderAnalysisPending(ctx, input.Key, true); err != nil {
				return err
			}
			if err = s.scheduleQualificationInput(ctx, input); err != nil {
				return err
			}
		}
		cursor = qualificationKey{}
		if len(keys) == limit {
			cursor = keys[len(keys)-1].qualificationKey
		}
		if _, err := db.ExecContext(ctx, `
			UPDATE procurement_qualification_cursor SET source = $1, external_id = $2 WHERE singleton
		`, cursor.Source, cursor.ExternalID); err != nil {
			return fmt.Errorf("advancing qualification cursor: %w", err)
		}
		return nil
	})
}

// urgentHorizon is how far before its deadline a procurement starts to jump the qualification queue.
const urgentHorizon = 30 * 24 * time.Hour

// urgentRetryAt is the claim time of a freshly scheduled procurement: the nearer the deadline, the
// earlier the time in the past, so ClaimQualification (ORDER BY retry_at) takes the urgent ones first
// whatever the order the cursor scheduled them in. A procurement without a deadline, a far one and one
// whose deadline has passed (its result would be stale) keep the plain time.
func urgentRetryAt(deadline *time.Time, now time.Time) time.Time {
	if deadline == nil || !deadline.After(now) {
		return now
	}
	remaining := deadline.Sub(now)
	if remaining >= urgentHorizon {
		return now
	}
	return now.Add(-(urgentHorizon - remaining))
}

func (s *Storage) scheduleQualificationInput(ctx context.Context, input entities.QualificationInput) error {
	ready := !input.WaitingForImport()
	// The deadline shifts the claim time only when a new result is scheduled (a new input or pipeline
	// version, or the first schedule). Rechecks of the same version, such as truncated evidence, keep
	// the plain time so they cannot push themselves to the front on every pass of the cursor.
	_, err := s.connection(ctx).ExecContext(ctx, `
		INSERT INTO procurement_qualification (source, external_id, input_version, pipeline_version, retry_at)
		VALUES ($1, $2, $3, $4, CASE WHEN $5::BOOL THEN $6::TIMESTAMPTZ END)
		ON CONFLICT (source, external_id) DO UPDATE SET
			input_version = excluded.input_version, pipeline_version = excluded.pipeline_version,
			retry_at = CASE
				WHEN procurement_qualification.input_version <> excluded.input_version
				  OR procurement_qualification.pipeline_version <> excluded.pipeline_version THEN excluded.retry_at
				WHEN $5::BOOL THEN now()
			END,
			attempts = 0, lease_token = NULL, lease_until = NULL, admission = NULL
		WHERE procurement_qualification.input_version <> excluded.input_version
		   OR procurement_qualification.pipeline_version <> excluded.pipeline_version
		   OR ($5 AND procurement_qualification.retry_at IS NULL
		          AND procurement_qualification.admission IS NULL AND procurement_qualification.attempts = 0)
		   OR ($5 AND (procurement_qualification.lease_until IS NULL OR procurement_qualification.lease_until <= now())
		          AND procurement_qualification.admission @> '[{"conditions":[{"reasonCode":"truncated_evidence"}]}]'::JSONB)
		   OR (NOT $5 AND procurement_qualification.admission IS NOT NULL)
		   OR (NOT $5 AND procurement_qualification.retry_at IS NOT NULL)
	`, input.Key.Source, input.Key.ExternalID, input.Version, input.PipelineVersion, ready,
		urgentRetryAt(input.Card.Deadline, time.Now()))
	if err != nil {
		return fmt.Errorf("scheduling procurement qualification: %w", err)
	}
	return s.setTenderAnalysisPending(ctx, input.Key, true)
}

func (s *Storage) qualificationResultCurrent(
	ctx context.Context,
	input entities.QualificationInput,
) (bool, error) {

	if input.WaitingForImport() {
		return false, nil
	}
	var stored struct {
		InputVersion    string     `db:"input_version"`
		PipelineVersion string     `db:"pipeline_version"`
		RetryAt         *time.Time `db:"retry_at"`
		LeaseUntil      *time.Time `db:"lease_until"`
		Admission       []byte     `db:"admission"`
		Truncated       bool       `db:"truncated"`
	}
	err := s.connection(ctx).GetContext(ctx, &stored, `
		SELECT input_version, pipeline_version, retry_at, lease_until, admission,
			coalesce(admission @> '[{"conditions":[{"reasonCode":"truncated_evidence"}]}]'::JSONB, false)
				AS truncated
		FROM procurement_qualification WHERE (source, external_id) = ($1, $2)
	`, input.Key.Source, input.Key.ExternalID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading stored qualification state: %w", err)
	}
	currentVersion := false
	for _, version := range input.CompatibleVersions {
		if stored.InputVersion == version {
			currentVersion = true
			break
		}
	}
	truncatedDue := stored.Truncated && (stored.LeaseUntil == nil || !stored.LeaseUntil.After(time.Now()))
	return !truncatedDue && currentVersion && stored.PipelineVersion == input.PipelineVersion &&
		stored.RetryAt == nil && string(stored.Admission) != "null" && len(stored.Admission) > 0, nil
}

func (s *Storage) reconcileTenderAnalysis(ctx context.Context, key entities.ProcurementKey) error {
	var pipeline string
	err := s.connection(ctx).GetContext(ctx, &pipeline, `
		SELECT pipeline_version FROM procurement_qualification
		WHERE (source, external_id) = ($1, $2)
	`, key.Source, key.ExternalID)
	hasResult := !errors.Is(err, sql.ErrNoRows)
	if err != nil {
		if hasResult {
			return fmt.Errorf("reading tender analysis pipeline: %w", err)
		}
		pipeline = ""
	}
	input, err := s.qualificationInput(ctx, key, pipeline)
	if err != nil {
		return err
	}
	if input.CardVersion != "" {
		if err = s.saveTenderListSnapshot(ctx, input.Key, input.Card, input.Documents); err != nil {
			return err
		}
	}
	if !hasResult {
		return nil
	}
	current, err := s.qualificationResultCurrent(ctx, input)
	if err != nil {
		return err
	}
	if current {
		return s.setTenderAnalysisPending(ctx, key, false)
	}
	return nil
}

// ReconcileLegacyTenderAnalysis classifies rows created before analysis_pending existed.
//
//nolint:gocognit // Exact snapshot backfill and state classification must share the locked transaction.
func (s *Storage) ReconcileLegacyTenderAnalysis(
	ctx context.Context,
	pipeline string,
	limit int,
) (int, bool, error) {

	if pipeline == "" {
		return 0, false, errors.New("qualification pipeline version is required")
	}
	if limit <= 0 {
		return 0, false, errors.New("legacy tender analysis page size must be positive")
	}
	processed := 0
	remaining := false
	err := s.RunInTx(ctx, func(ctx context.Context) error {
		processed = 0
		remaining = false
		var keys []struct {
			qualificationKey

			AnalysisPending *bool `db:"analysis_pending"`
		}
		if err := s.connection(ctx).SelectContext(ctx, &keys, `
			SELECT source, external_id, analysis_pending FROM procurement
			WHERE status IN ('open', 'unknown') AND (
				analysis_pending IS NULL OR
				(coalesce(card_hash, '') <> '' AND qualification_summary->'read' IS NULL)
			)
			ORDER BY source, external_id LIMIT $1 FOR UPDATE SKIP LOCKED
		`, limit); err != nil {
			return fmt.Errorf("listing legacy tender analysis rows: %w", err)
		}
		for _, key := range keys {
			input, err := s.qualificationInput(ctx, key.domain(), pipeline)
			if err != nil {
				return err
			}
			if input.CardVersion != "" {
				if err = s.saveTenderListSnapshot(ctx, input.Key, input.Card, input.Documents); err != nil {
					return err
				}
			}
			if key.AnalysisPending == nil {
				current, currentErr := s.qualificationResultCurrent(ctx, input)
				if currentErr != nil {
					return currentErr
				}
				if err = s.setTenderAnalysisPending(ctx, input.Key, !current); err != nil {
					return err
				}
			}
			processed++
		}
		if err := s.connection(ctx).GetContext(ctx, &remaining, `
			SELECT EXISTS (
				SELECT 1 FROM procurement
				WHERE status IN ('open', 'unknown') AND (
					analysis_pending IS NULL OR
					(coalesce(card_hash, '') <> '' AND qualification_summary->'read' IS NULL)
				)
			)
		`); err != nil {
			return fmt.Errorf("checking legacy tender analysis rows: %w", err)
		}
		return nil
	})
	return processed, remaining, err
}

func (s *Storage) ListTenderStateKeys(
	ctx context.Context,
	after entities.ProcurementKey,
	limit int,
) ([]entities.ProcurementKey, error) {

	if limit <= 0 {
		return nil, errors.New("tender state page size must be positive")
	}
	var rows []qualificationKey
	if err := s.connection(ctx).SelectContext(ctx, &rows, `
		SELECT source, external_id FROM procurement
		WHERE status IN ('open', 'unknown') AND (source,external_id) > ($1,$2)
		ORDER BY source,external_id LIMIT $3
	`, after.Source, after.ExternalID, limit); err != nil {
		return nil, fmt.Errorf("listing tender state keys: %w", err)
	}
	keys := make([]entities.ProcurementKey, len(rows))
	for i, row := range rows {
		keys[i] = row.domain()
	}
	return keys, nil
}

func (s *Storage) RebuildTenderState(
	ctx context.Context,
	key entities.ProcurementKey,
	settings entities.ProcurementFixtureSettings,
) error {

	if settings.QualificationVersion == "" {
		return errors.New("qualification pipeline version is required")
	}
	return s.RunInTx(ctx, func(ctx context.Context) error {
		var present bool
		err := s.connection(ctx).GetContext(ctx, &present, `
			SELECT true FROM procurement
			WHERE (source,external_id)=($1,$2) AND status IN ('open', 'unknown') FOR UPDATE
		`, key.Source, key.ExternalID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("locking tender state: %w", err)
		}
		input, err := s.qualificationInput(ctx, key, settings.QualificationVersion)
		if err != nil {
			return err
		}
		if input.CardVersion != "" {
			if err = s.writeTenderListSnapshot(ctx, input.Key, input.Card, input.Documents); err != nil {
				return err
			}
		} else if err = s.writeTenderListSummaryUnit(ctx, input.Card.ProcurementSummary); err != nil {
			return err
		}
		current, err := s.qualificationResultCurrent(ctx, input)
		if err != nil {
			return err
		}
		if err = s.writeTenderAnalysisPending(ctx, input.Key, !current); err != nil {
			return err
		}
		return s.rebuildTenderListMatchingState(ctx, input.Key, settings)
	})
}

func (s *Storage) ClaimQualification(ctx context.Context, version string) (*entities.QualificationInput, error) {
	token := rand.Text()
	var input *entities.QualificationInput
	err := s.RunInTx(ctx, func(ctx context.Context) error {
		input = nil
		var row struct {
			qualificationKey

			InputVersion string    `db:"input_version"`
			LeaseUntil   time.Time `db:"lease_until"`
			Attempts     int       `db:"attempts"`
		}
		err := s.connection(ctx).GetContext(ctx, &row, `
			WITH due AS (
				SELECT q.source, q.external_id FROM procurement_qualification q
				JOIN procurement p USING (source, external_id)
				WHERE p.status <> 'awaiting_open' AND q.pipeline_version = $1 AND q.retry_at <= now() AND q.attempts < 3
				  AND (q.lease_until IS NULL OR q.lease_until <= now())
				ORDER BY q.retry_at, q.source, q.external_id LIMIT 1
			)
			UPDATE procurement_qualification q SET
				lease_token = $2, lease_until = now() + INTERVAL '10 minutes', attempts = q.attempts + 1
			FROM due WHERE (q.source, q.external_id) = (due.source, due.external_id)
			RETURNING q.source, q.external_id, q.input_version, q.lease_until, q.attempts
		`, version, token)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("claiming procurement qualification: %w", err)
		}
		current, err := s.qualificationInput(ctx, row.domain(), version)
		if err != nil {
			return err
		}
		if !containsQualificationVersion(current.CompatibleVersions, row.InputVersion) || current.WaitingForImport() {
			return s.scheduleQualificationInput(ctx, current)
		}
		current.Version = row.InputVersion
		current.LeaseToken, current.LeaseUntil, current.Attempts = token, row.LeaseUntil, row.Attempts
		input = &current
		return nil
	})
	return input, err
}

func containsQualificationVersion(versions []string, value string) bool {
	for _, version := range versions {
		if version == value && value != "" {
			return true
		}
	}
	return false
}

func (s *Storage) SaveQualification(
	ctx context.Context,
	input entities.QualificationInput,
	decisions []entities.QualificationAdmission,
	retryAt *time.Time,
) error {

	data, encodeErr := json.Marshal(decisions)
	if encodeErr != nil {
		return fmt.Errorf("encoding qualification admission: %w", encodeErr)
	}
	return s.RunInTx(ctx, func(ctx context.Context) error {
		current, err := s.qualificationInput(ctx, input.Key, input.PipelineVersion)
		if err != nil {
			return err
		}
		if current.WaitingForImport() || !containsQualificationVersion(current.CompatibleVersions, input.Version) ||
			permitsExpired(current.Card.Deadline, decisions, time.Now()) {

			return storage.ErrStaleQualification
		}
		result, err := s.connection(ctx).ExecContext(ctx, `
			UPDATE procurement_qualification SET admission = $6::JSONB, retry_at = $7, lease_token = NULL, lease_until = NULL
			WHERE (source, external_id) = ($1, $2) AND input_version = $3 AND pipeline_version = $4
				AND lease_token = $5 AND lease_until > now()
		`, input.Key.Source, input.Key.ExternalID, input.Version, input.PipelineVersion, input.LeaseToken,
			string(data), retryAt)
		if err != nil {
			return fmt.Errorf("saving procurement qualification: %w", err)
		}
		changed, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("checking qualification write: %w", err)
		}
		if changed != 1 {
			return storage.ErrStaleQualification
		}
		if err = s.rebuildTenderListAdmissionState(ctx, input.Key); err != nil {
			return err
		}
		return s.setTenderAnalysisPending(ctx, input.Key, retryAt != nil)
	})
}

func permitsExpired(deadline *time.Time, decisions []entities.QualificationAdmission, now time.Time) bool {
	if deadline == nil || deadline.After(now) {
		return false
	}
	for _, decision := range decisions {
		if decision.Selection != entities.QualificationNone {
			return true
		}
	}
	return false
}

func (s *Storage) ReadQualification(
	ctx context.Context, key entities.ProcurementKey, version string,
) (entities.QualificationInput, []entities.QualificationAdmission, error) {

	var current entities.QualificationInput
	var decisions []entities.QualificationAdmission
	err := s.RunInReadTx(ctx, func(ctx context.Context) error {
		decisions = nil
		var err error
		current, err = s.qualificationInput(ctx, key, version)
		if err != nil {
			return err
		}
		if current.WaitingForImport() {
			return nil
		}
		if current.Card.Status == entities.ProcurementStatusOpen && current.Card.Deadline != nil &&
			!current.Card.Deadline.After(time.Now()) {

			return nil
		}
		var data []byte
		err = s.connection(ctx).GetContext(ctx, &data, `
			SELECT q.admission FROM procurement_qualification q
			JOIN procurement p USING (source, external_id)
			WHERE (q.source, q.external_id) = ($1, $2)
			  AND q.input_version = ANY($3::STRING[]) AND q.pipeline_version = $4
			  AND q.admission IS NOT NULL AND q.retry_at IS NULL AND p.analysis_pending = false
		`, key.Source, key.ExternalID, current.CompatibleVersions, version)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("reading procurement qualification: %w", err)
		}
		if err = json.Unmarshal(data, &decisions); err != nil {
			return fmt.Errorf("decoding procurement qualification: %w", err)
		}
		return nil
	})
	return current, decisions, err
}

func (s *Storage) qualificationInput(
	ctx context.Context, key entities.ProcurementKey, pipeline string,
) (entities.QualificationInput, error) {

	var row struct {
		Status          entities.ProcurementStatus `db:"status"`
		CardVersion     string                     `db:"card_version"`
		Card            []byte                     `db:"card"`
		Summary         []byte                     `db:"summary"`
		CardChanged     bool                       `db:"card_changed"`
		CardUnavailable bool                       `db:"card_unavailable"`
	}
	err := s.connection(ctx).GetContext(ctx, &row, `
		SELECT p.status, coalesce(v.hash, '') AS card_version, coalesce(v.card, p.summary) AS card,
			coalesce(p.qualification_summary->'fingerprint', p.summary) AS summary,
			CASE WHEN p.qualification_summary IS NOT NULL THEN
			    ((p.qualification_summary->'observed') - 'updatedAt') IS DISTINCT FROM (p.summary - 'updatedAt')
			ELSE (w.retry_at IS NOT NULL OR w.last_error IS NOT NULL) AND (
				p.next_refresh IS NOT NULL OR coalesce(p.summary->>'status' <> p.status, false)
				OR coalesce(p.summary->>'title' <> v.card->>'title', false)
				OR coalesce(p.summary->>'deadline' <> v.card->>'deadline', false)
				OR coalesce(p.summary->>'initialPrice' <> v.card->>'initialPrice', false)
				OR coalesce(p.summary->>'smallBusinessesOnly' <> v.card->>'smallBusinessesOnly', false)
			) END AS card_changed,
			(w.source IS NOT NULL AND w.retry_at IS NULL AND w.last_error IS NOT NULL) AS card_unavailable
		FROM procurement p
		LEFT JOIN procurement_card_version v
		  ON (v.source, v.external_id, v.hash) = (p.source, p.external_id, p.card_hash)
		LEFT JOIN procurement_work w
		  ON (w.source, w.external_id, w.stage, w.file_key) = (p.source, p.external_id, 'card', '')
		WHERE (p.source, p.external_id) = ($1, $2)
	`, key.Source, key.ExternalID)
	if err != nil {
		return entities.QualificationInput{}, fmt.Errorf("reading qualification card: %w", err)
	}
	input := entities.QualificationInput{
		Key: key, CardVersion: row.CardVersion, PipelineVersion: pipeline,
		CardChanged:     row.CardChanged,
		CardUnavailable: row.CardUnavailable && (row.CardVersion == "" || row.CardChanged),
	}
	if err = json.Unmarshal(row.Card, &input.Card); err != nil {
		return input, fmt.Errorf("decoding qualification card: %w", err)
	}
	input.Card.Status, input.Card.Key = row.Status, key
	if input.CardVersion != "" {
		input.Documents, err = s.qualificationDocuments(ctx, input)
		if err != nil {
			return input, err
		}
	}
	stable := stableQualificationInput(input)
	currentExpired := stable.Card.Deadline != nil && !stable.Card.Deadline.After(time.Now())
	for _, expired := range []bool{false, true} {
		// Retain the original listing so identical confirmed cards keep existing verdicts.
		payload, encodeErr := json.Marshal(struct {
			Input   entities.QualificationInput `json:"input"`
			Summary json.RawMessage             `json:"summary"`
			Expired bool                        `json:"expired"`
		}{Input: stable, Summary: json.RawMessage(row.Summary), Expired: expired})
		if encodeErr != nil {
			return input, fmt.Errorf("encoding qualification snapshot: %w", encodeErr)
		}
		version := fingerprint(payload)
		input.CompatibleVersions = append(input.CompatibleVersions, version)
		if expired == currentExpired {
			input.Version = version
		}
	}
	return input, nil
}

func stableQualificationInput(input entities.QualificationInput) entities.QualificationInput {
	stable := input
	stable.Card.Files = append([]entities.ProcurementFile(nil), input.Card.Files...)
	for i := range stable.Card.Files {
		stable.Card.Files[i].URL = entities.UnsignedProcurementURL(stable.Card.Files[i].URL)
	}
	stable.Documents = append([]entities.QualificationDocument(nil), input.Documents...)
	for i := range stable.Documents {
		document := &stable.Documents[i]
		document.File.URL = entities.UnsignedProcurementURL(document.File.URL)
		if document.Object != nil && document.Object.DownloadName != "" {
			object := *document.Object
			object.DownloadName = ""
			document.Object = &object
		}
	}
	return stable
}

func (s *Storage) qualificationDocuments(
	ctx context.Context, input entities.QualificationInput,
) ([]entities.QualificationDocument, error) {

	var rows []struct {
		File   []byte `db:"file"`
		Object []byte `db:"object"`
		State  string `db:"state"`
	}
	err := s.connection(ctx).SelectContext(ctx, &rows, `
		SELECT f.file, coalesce(v.object, '{}'::JSONB) AS object,
			CASE
				WHEN v.hash IS NOT NULL THEN 'ready'
				WHEN w.file_key IS NOT NULL AND w.retry_at IS NULL THEN 'unavailable'
				WHEN w.retry_at IS NOT NULL THEN 'pending'
				ELSE 'missing'
			END AS state
		FROM procurement_file f
		LEFT JOIN procurement_file_version v
		  ON (v.source,v.external_id,v.file_key,v.hash) = (f.source,f.external_id,f.file_key,f.content_hash)
		LEFT JOIN procurement_work w
		  ON (w.source,w.external_id,w.stage,w.file_key) = (f.source,f.external_id,'attachment',f.file_key)
		WHERE (f.source,f.external_id) = ($1,$2) AND f.active ORDER BY f.file_key
	`, input.Key.Source, input.Key.ExternalID)
	if err != nil {
		return nil, fmt.Errorf("reading qualification attachments: %w", err)
	}
	byID := make(map[string]entities.QualificationDocument, len(rows))
	fileIDs := make([]string, 0, len(rows))
	for _, row := range rows {
		doc := entities.QualificationDocument{State: row.State}
		if err = json.Unmarshal(row.File, &doc.File); err != nil {
			return nil, fmt.Errorf("decoding attachment metadata: %w", err)
		}
		if row.State == "ready" {
			doc.Object = new(entities.ProcurementObject)
			if err = json.Unmarshal(row.Object, doc.Object); err != nil {
				return nil, fmt.Errorf("decoding attachment version: %w", err)
			}
		}
		id := procurementFileID(doc.File)
		fileIDs = append(fileIDs, id)
		byID[id] = doc
	}
	docs := make([]entities.QualificationDocument, 0, len(input.Card.Files)+1)
	for _, file := range input.Card.Files {
		id := procurementFileID(file)
		doc, present := byID[id]
		if !present {
			doc = entities.QualificationDocument{File: file, State: qualificationDocumentMissing}
		}
		delete(byID, id)
		docs = append(docs, doc)
	}
	if input.Card.Partial {
		for _, id := range fileIDs {
			if doc, present := byID[id]; present {
				docs = append(docs, doc)
			}
		}
		return docs, nil
	}
	if len(byID) > 0 {
		docs = append(docs, entities.QualificationDocument{State: "unexpected"})
	}
	return docs, nil
}

func procurementFileID(file entities.ProcurementFile) string {
	return entities.ProcurementFileIdentity(file)
}
