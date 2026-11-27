package cockroach

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/matching"
)

// ReadFixtures returns only current, still-open saved admissions. The caller owns the surrounding read transaction.
//
//nolint:gocognit,funlen // Cursor pagination and current-input filtering must share one snapshot.
func (s *Storage) ReadFixtures(
	ctx context.Context,
	settings entities.ProcurementFixtureSettings,
	snapshotAt time.Time,
	limit int,
) ([]entities.ProcurementFixtureRecord, error) {

	if limit <= 0 {
		return nil, errors.New("fixture page size must be positive")
	}
	type candidate struct {
		qualificationKey

		ObservedAt time.Time `db:"last_seen"`
	}
	if settings.QualificationVersion == "" || settings.Index == "" ||
		settings.MatchingPipeline == "" {

		return nil, errors.New("fixture read settings are incomplete")
	}
	var legacyAnalysis bool
	if err := s.connection(ctx).GetContext(ctx, &legacyAnalysis, `
		SELECT EXISTS (
			SELECT 1 FROM procurement
			WHERE status IN ('open', 'unknown') AND analysis_pending IS NULL
		)
	`); err != nil {
		return nil, fmt.Errorf("checking tender analysis reconciliation: %w", err)
	}
	if legacyAnalysis {
		return nil, errors.New("tender analysis reconciliation is incomplete")
	}
	generation, err := s.IndexGeneration(ctx, settings.Index)
	if err != nil {
		return nil, fmt.Errorf("reading matching index generation: %w", err)
	}
	records := make([]entities.ProcurementFixtureRecord, 0, min(limit, 100))
	cursor := qualificationKey{}
	for len(records) < limit {
		var candidates []candidate
		selectErr := s.connection(ctx).SelectContext(ctx, &candidates, `
			SELECT q.source, q.external_id, p.last_seen
			FROM procurement_qualification q
			JOIN procurement p USING (source, external_id)
			WHERE q.admission IS NOT NULL AND q.retry_at IS NULL AND q.pipeline_version = $1
			  AND p.analysis_pending = false
			  AND p.status IN ('open', 'unknown')
			  AND (q.source, q.external_id) > ($2, $3)
			ORDER BY q.source, q.external_id
			LIMIT $4
		`, settings.QualificationVersion, cursor.Source, cursor.ExternalID, limit)
		if selectErr != nil {
			return nil, fmt.Errorf("listing fixture candidates: %w", selectErr)
		}
		if len(candidates) == 0 {
			break
		}
		for _, candidate := range candidates {
			cursor = candidate.qualificationKey
			input, inputErr := s.qualificationInput(
				ctx,
				candidate.domain(),
				settings.QualificationVersion,
			)
			if inputErr != nil {
				return nil, inputErr
			}
			if input.WaitingForImport() || input.Card.Deadline == nil ||
				!input.Card.Deadline.After(snapshotAt) {

				continue
			}

			var raw []byte
			err = s.connection(ctx).GetContext(ctx, &raw, `
				SELECT admission FROM procurement_qualification
				WHERE (source, external_id) = ($1, $2)
				  AND input_version = ANY($3::STRING[]) AND pipeline_version = $4 AND retry_at IS NULL
			`, candidate.Source, candidate.ExternalID, input.CompatibleVersions, settings.QualificationVersion)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return nil, fmt.Errorf("reading saved qualification: %w", err)
			}
			var admissions []entities.QualificationAdmission
			if err = json.Unmarshal(raw, &admissions); err != nil {
				return nil, fmt.Errorf("decoding saved qualification: %w", err)
			}
			for _, admission := range admissions {
				if admission.State == entities.QualificationExcluded ||
					admission.EvaluationState == entities.QualificationEvaluationPending {

					continue
				}
				record := entities.ProcurementFixtureRecord{
					Input:      input,
					Admission:  admission,
					ObservedAt: candidate.ObservedAt,
				}
				if err = s.readFixtureMatch(ctx, &record, settings, generation); err != nil {
					return nil, err
				}
				records = append(records, record)
				if len(records) == limit {
					return records, nil
				}
			}
		}
		if len(candidates) < limit {
			break
		}
	}
	return records, nil
}

func (s *Storage) readFixtureMatch(
	ctx context.Context,
	record *entities.ProcurementFixtureRecord,
	settings entities.ProcurementFixtureSettings,
	generation string,
) error {

	if generation == "" {
		return nil
	}
	var version string
	wantVersion := matching.Digest(
		record.Input.Version,
		settings.QualificationVersion,
		generation,
		settings.MatchingPipeline,
	)
	wantScope := matching.Digest(
		settings.MatchingPipeline,
		settings.QualificationVersion,
		generation,
	)
	err := s.connection(ctx).GetContext(ctx, &version, `
		SELECT version FROM procurement_match
		WHERE (source, external_id, lot, version, scope) = ($1, $2, $3, $4, $5)
	`, record.Input.Key.Source, record.Input.Key.ExternalID, record.Admission.LotID, wantVersion, wantScope)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("reading saved matching version: %w", err)
	}
	rows, err := s.MatchRows(ctx, entities.MatchKey{
		ProcurementKey: record.Input.Key, Lot: record.Admission.LotID, Version: version,
	})
	if err != nil {
		return fmt.Errorf("reading saved matching rows: %w", err)
	}
	record.MatchRows = rows
	vendors, err := s.readTenderVendors(ctx, record.Input.Key.Source, record.Input.Key.ExternalID)
	if err != nil {
		return err
	}
	for _, vendor := range vendors {
		if vendor.Lot != record.Admission.LotID || vendor.Version != wantVersion || vendor.Scope != wantScope ||
			containsVendor(record.Vendors, vendor.Vendor) {

			continue
		}
		record.Vendors = append(record.Vendors, vendor.Vendor)
	}
	return nil
}
