package cockroach

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/storage"
)

type subjectFirstRequeueCandidate struct {
	entry     storage.SubjectFirstRequeueEntry
	admission []byte
}

// PreviewSubjectFirstRequeue builds a manifest entry for a current subject-first (cascade) result without changing it.
func (s *Storage) PreviewSubjectFirstRequeue(
	ctx context.Context, key entities.ProcurementKey, pipeline, subjectVersion string,
) (storage.SubjectFirstRequeueEntry, storage.SubjectFirstRequeueStatus, error) {

	var candidate subjectFirstRequeueCandidate
	var status storage.SubjectFirstRequeueStatus
	err := s.RunInReadTx(ctx, func(ctx context.Context) error {
		var err error
		candidate, status, err = s.subjectFirstRequeueCandidate(ctx, key, pipeline, subjectVersion, false)
		return err
	})
	return candidate.entry, status, err
}

// RequeueSubjectFirst resets a previewed result and its derived list and matching state atomically.
func (s *Storage) RequeueSubjectFirst(
	ctx context.Context, expected storage.SubjectFirstRequeueEntry,
) (storage.SubjectFirstRequeueStatus, error) {

	var status storage.SubjectFirstRequeueStatus
	err := s.RunInTx(ctx, func(ctx context.Context) error {
		candidate, currentStatus, err := s.subjectFirstRequeueCandidate(
			ctx, expected.Key, expected.PipelineVersion, expected.SubjectVersion, true,
		)
		status = currentStatus
		if err != nil || status != storage.SubjectFirstRequeueReady {
			return err
		}
		if candidate.entry != expected {
			status = storage.SubjectFirstRequeueStale
			return nil
		}
		status, err = s.resetSubjectFirstQualification(ctx, candidate)
		return err
	})
	return status, err
}

func (s *Storage) subjectFirstRequeueCandidate(
	ctx context.Context, key entities.ProcurementKey, pipeline, subjectVersion string, lock bool,
) (subjectFirstRequeueCandidate, storage.SubjectFirstRequeueStatus, error) {

	var result subjectFirstRequeueCandidate
	var row struct {
		InputVersion    string `db:"input_version"`
		PipelineVersion string `db:"pipeline_version"`
		Admission       []byte `db:"admission"`
		Leased          bool   `db:"leased"`
	}
	query := `
		SELECT input_version, pipeline_version, admission, COALESCE(lease_until > now(), false) AS leased
		FROM procurement_qualification WHERE (source, external_id)=($1,$2)`
	if lock {
		query += " FOR UPDATE"
	}
	err := s.connection(ctx).GetContext(ctx, &row, query, key.Source, key.ExternalID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return result, storage.SubjectFirstRequeueUnmarked, nil
	case err != nil:
		return result, "", fmt.Errorf("reading qualification for subject-first requeue: %w", err)
	case row.Leased:
		return result, storage.SubjectFirstRequeueLeased, nil
	case row.PipelineVersion != pipeline:
		return result, storage.SubjectFirstRequeueStale, nil
	case len(row.Admission) == 0:
		return result, storage.SubjectFirstRequeueUnmarked, nil
	}

	var admissions []entities.QualificationAdmission
	if err = json.Unmarshal(row.Admission, &admissions); err != nil {
		return result, "", fmt.Errorf("decoding admission for subject-first requeue: %w", err)
	}
	path := storedSubjectFirstPath(admissions, subjectVersion)
	if path == "" {
		return result, storage.SubjectFirstRequeueUnmarked, nil
	}
	input, err := s.qualificationInput(ctx, key, pipeline)
	if err != nil {
		return result, "", err
	}
	switch {
	case input.Card.SubmissionClosed(time.Now()):
		return result, storage.SubjectFirstRequeueClosed, nil
	case input.WaitingForImport() || input.CardVersion == "" || input.CardUnavailable:
		return result, storage.SubjectFirstRequeueWaiting, nil
	case input.Version != row.InputVersion:
		return result, storage.SubjectFirstRequeueStale, nil
	}
	result.entry = storage.SubjectFirstRequeueEntry{
		Key: key, InputVersion: row.InputVersion, PipelineVersion: pipeline, SubjectPath: path,
		SubjectVersion: subjectVersion, AdmissionFingerprint: fingerprint(row.Admission),
	}
	result.admission = row.Admission
	return result, storage.SubjectFirstRequeueReady, nil
}

func storedSubjectFirstPath(
	admissions []entities.QualificationAdmission,
	version string,
) entities.QualificationSubjectPath {

	var first entities.QualificationSubjectPath
	for _, admission := range admissions {
		for _, check := range admission.Conditions {
			if check.Code != entities.QualificationSoftware || check.SubjectVersion != version ||
				!check.Path.IsCanary() {

				continue
			}
			if admission.State == entities.QualificationExcluded && check.Verdict == entities.QualificationNo {
				return check.Path
			}
			if first == "" {
				first = check.Path
			}
		}
	}
	return first
}

func (s *Storage) resetSubjectFirstQualification(
	ctx context.Context, candidate subjectFirstRequeueCandidate,
) (storage.SubjectFirstRequeueStatus, error) {

	entry := candidate.entry
	result, err := s.connection(ctx).ExecContext(ctx, `
		UPDATE procurement_qualification SET
			admission=NULL, lease_token=NULL, lease_until=NULL, attempts=0, retry_at=now()
		WHERE (source, external_id)=($1,$2) AND input_version=$3 AND pipeline_version=$4 AND admission=$5::JSONB
			AND (lease_until IS NULL OR lease_until <= now())`,
		entry.Key.Source, entry.Key.ExternalID, entry.InputVersion, entry.PipelineVersion, string(candidate.admission))
	if err != nil {
		return "", fmt.Errorf("resetting subject-first qualification: %w", err)
	}
	count, err := result.RowsAffected()
	if err != nil {
		return "", fmt.Errorf("checking subject-first qualification reset: %w", err)
	}
	if count != 1 {
		return storage.SubjectFirstRequeueStale, nil
	}
	if err = s.rebuildTenderListAdmissionState(ctx, entry.Key); err != nil {
		return "", err
	}
	// Matching versions can be identical after requalification. Invalidate old work before making the result pending.
	if err = s.PruneMatches(ctx, entry.Key, nil); err != nil {
		return "", err
	}
	if err = s.setTenderAnalysisPending(ctx, entry.Key, true); err != nil {
		return "", err
	}
	return storage.SubjectFirstRequeueApplied, nil
}
