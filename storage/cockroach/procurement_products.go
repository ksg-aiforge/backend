package cockroach

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jmoiron/sqlx"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/matching"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/qualification"
	"git.limits.run/ksg/ai_forge/backend/storage"
)

const (
	catalogPositionMatched = "matched"
	tenderProductPageSize  = 100
)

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

// RefreshTenderProducts adopts existing matches after list settings and catalog generation are published.
func (s *Storage) RefreshTenderProducts(ctx context.Context, index string) error {
	if _, inTx := ctx.Value(txKey{}).(*sqlx.Tx); inTx {
		return errors.New("refreshing tender products requires independent transactions")
	}
	if index == "" {
		return nil
	}
	settings, scope, err := s.ReadTenderListSettings(ctx)
	if errors.Is(err, storage.ErrTenderListNotPrepared) {
		return nil
	}
	if err != nil {
		return err
	}
	if settings.Index != index || scope == "" {
		return nil
	}
	var cursor qualificationKey
	for {
		keys, listErr := s.listStaleTenderProductKeys(ctx, scope, cursor)
		if listErr != nil {
			return listErr
		}
		for _, key := range keys {
			current, refreshErr := s.refreshStaleTenderProducts(ctx, index, scope, key.domain())
			if refreshErr != nil {
				return fmt.Errorf("refreshing tender products %s/%s: %w", key.Source, key.ExternalID, refreshErr)
			}
			if !current {
				return nil
			}
		}
		if len(keys) < tenderProductPageSize {
			return nil
		}
		cursor = keys[len(keys)-1]
	}
}

func (s *Storage) listStaleTenderProductKeys(
	ctx context.Context, scope string, after qualificationKey,
) ([]qualificationKey, error) {

	var keys []qualificationKey
	err := s.connection(ctx).SelectContext(ctx, &keys, `
		SELECT DISTINCT m.source,m.external_id FROM procurement_match m
		WHERE m.scope=$1 AND (m.source,m.external_id)>($2,$3)
		  AND EXISTS (
			SELECT 1 FROM procurement_list_unit u WHERE (u.source,u.external_id)=(m.source,m.external_id)
			  AND u.list_product_scope<>$1
		  )
		ORDER BY m.source,m.external_id LIMIT $4
	`, scope, after.Source, after.ExternalID, tenderProductPageSize)
	if err != nil {
		return nil, fmt.Errorf("reading stale tender product keys: %w", err)
	}
	return keys, nil
}

func (s *Storage) refreshStaleTenderProducts(
	ctx context.Context, index, scope string, key entities.ProcurementKey,
) (bool, error) {

	var current bool
	err := s.RunInTx(ctx, func(ctx context.Context) error {
		var settings tenderListProjectionSettings
		err := s.connection(ctx).GetContext(ctx, &settings, `
			SELECT fingerprint,qualification_version,index_name,matching_pipeline,matching_scope,prepared
			FROM procurement_list_projection WHERE singleton AND prepared AND index_name=$1 AND matching_scope=$2
		`, index, scope)
		current = !errors.Is(err, sql.ErrNoRows)
		if !current {
			return nil
		}
		if err != nil {
			return fmt.Errorf("reading tender product refresh settings: %w", err)
		}
		return s.refreshTenderProductState(ctx, settings, key)
	})
	return current, err
}
