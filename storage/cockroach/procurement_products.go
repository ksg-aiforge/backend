package cockroach

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/matching"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/qualification"
)

const catalogPositionMatched = "matched"

func tenderProductState(lots [][]entities.MatchState) entities.TenderProductState {
	if len(lots) == 0 {
		return entities.TenderProductsNotCalculated
	}
	var found, missing, review bool
	for _, rows := range lots {
		if len(rows) < 2 || rows[0].Unit != "" || !rows[0].Done || rows[0].Reason != "" {
			return entities.TenderProductsNotCalculated
		}
		var root struct {
			Complete bool `json:"complete"`
		}
		if json.Unmarshal(rows[0].Output, &root) != nil || !root.Complete {
			return entities.TenderProductsNotCalculated
		}
		// The root and all of its child positions are created in one transaction.
		for _, row := range rows[1:] {
			var position struct {
				State string `json:"state"`
			}
			if row.Unit == "" || !row.Done || row.Reason != "" || json.Unmarshal(row.Output, &position) != nil {
				return entities.TenderProductsNotCalculated
			}
			switch position.State {
			case catalogPositionMatched:
				found = true
			case "no_match":
				missing = true
			case "needs_data":
				review = true
			default:
				return entities.TenderProductsNotCalculated
			}
		}
	}
	switch {
	case review || (found && missing):
		return entities.TenderProductsReview
	case found:
		return entities.TenderProductsFound
	default:
		return entities.TenderProductsNotFound
	}
}

func (s *Storage) refreshTenderProductState(
	ctx context.Context,
	settings tenderListProjectionSettings,
	key entities.ProcurementKey,
) error {

	lots, err := s.currentTenderProductMatches(ctx, settings, key)
	if err != nil {
		return err
	}
	_, err = s.connection(ctx).ExecContext(ctx, `
		UPDATE procurement_list_unit SET list_product_state=$3,list_product_scope=$4
		WHERE (source,external_id)=($1,$2)
		  AND (list_product_state,list_product_scope) IS DISTINCT FROM ($3,$4)
	`, key.Source, key.ExternalID, tenderProductState(lots), settings.MatchingScope)
	if err != nil {
		return fmt.Errorf("saving tender product state: %w", err)
	}
	return nil
}

func (s *Storage) currentTenderProductMatches(
	ctx context.Context,
	settings tenderListProjectionSettings,
	key entities.ProcurementKey,
) ([][]entities.MatchState, error) {

	if settings.MatchingScope == "" {
		return nil, nil
	}
	var input struct {
		InputVersion string          `db:"input_version"`
		Admission    json.RawMessage `db:"admission"`
	}
	err := s.connection(ctx).GetContext(ctx, &input, `
		SELECT q.input_version,q.admission
		FROM procurement_qualification q JOIN procurement p USING(source,external_id)
		WHERE (q.source,q.external_id)=($1,$2) AND q.pipeline_version=$3
		  AND q.admission IS NOT NULL AND q.retry_at IS NULL
		  AND p.analysis_pending IS FALSE AND p.card_hash IS NOT NULL
	`, key.Source, key.ExternalID, settings.QualificationVersion)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading product state qualification: %w", err)
	}
	var admissions []entities.QualificationAdmission
	if err = json.Unmarshal(input.Admission, &admissions); err != nil {
		return nil, fmt.Errorf("decoding product state admission: %w", err)
	}
	generation, err := s.IndexGeneration(ctx, settings.Index)
	if err != nil {
		return nil, fmt.Errorf("reading product state catalog generation: %w", err)
	}
	if generation == "" || settings.MatchingScope != matching.Digest(
		settings.MatchingPipeline, settings.QualificationVersion, generation,
	) {

		return nil, nil
	}
	version := matching.Digest(input.InputVersion, settings.QualificationVersion, generation, settings.MatchingPipeline)
	eligible := make([]string, 0, len(admissions))
	for _, stored := range admissions {
		admission := qualification.CompleteAdmission(stored)
		if admission.State != entities.QualificationAdmitted ||
			admission.EvaluationState == entities.QualificationEvaluationPending ||
			(admission.Selection != entities.QualificationFull && admission.Selection != entities.QualificationPreliminary) {

			continue
		}
		eligible = append(eligible, admission.LotID)
	}
	if len(eligible) == 0 {
		return nil, nil
	}
	return s.readTenderProductPositions(ctx, key, settings.MatchingScope, version, eligible)
}

func (s *Storage) readTenderProductPositions(
	ctx context.Context,
	key entities.ProcurementKey,
	scope, version string,
	eligible []string,
) ([][]entities.MatchState, error) {

	var rows []struct {
		entities.MatchState

		Lot string `db:"lot"`
	}
	if err := s.connection(ctx).SelectContext(ctx, &rows, `
		SELECT w.lot,w.unit,w.done,w.reason,CASE WHEN w.unit='' THEN jsonb_build_object('complete',w.output->'complete')
			ELSE jsonb_build_object('state',w.output->'state') END AS output
		FROM procurement_match m JOIN procurement_match_work w USING(source,external_id,lot)
		WHERE m.source=$1 AND m.external_id=$2 AND m.scope=$3 AND m.version=$4 AND m.lot=ANY($5::STRING[])
		ORDER BY w.lot,w.unit
	`, key.Source, key.ExternalID, scope, version, eligible); err != nil {
		return nil, fmt.Errorf("reading tender product positions: %w", err)
	}
	byLot := make(map[string][]entities.MatchState, len(eligible))
	for _, row := range rows {
		byLot[row.Lot] = append(byLot[row.Lot], row.MatchState)
	}
	lots := make([][]entities.MatchState, 0, len(eligible))
	for _, lot := range eligible {
		lots = append(lots, byLot[lot])
	}
	return lots, nil
}

func (s *Storage) refreshTenderProductsForScope(ctx context.Context, settings tenderListProjectionSettings) error {
	if settings.MatchingScope == "" {
		return nil
	}
	var keys []qualificationKey
	if err := s.connection(ctx).SelectContext(ctx, &keys, `
		SELECT DISTINCT source,external_id FROM procurement_match WHERE scope=$1
	`, settings.MatchingScope); err != nil {
		return fmt.Errorf("reading tender product keys for matching scope: %w", err)
	}
	for _, key := range keys {
		if err := s.refreshTenderProductState(ctx, settings, key.domain()); err != nil {
			return err
		}
	}
	return nil
}
