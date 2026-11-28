package cockroach

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/matching"
	"git.limits.run/ksg/ai_forge/backend/storage"
)

func TestTenderProductProjectionKeepsStaleResultsVisible(t *testing.T) {
	store := procurementTestStore(t)
	key := entities.ProcurementKey{Source: "product-status-" + rand.Text(), ExternalID: "1"}
	now := time.Now().UTC()
	settings := entities.ProcurementFixtureSettings{
		QualificationVersion: "rules-test",
		MatchingPipeline:     "matching-test",
		Index:                key.Source,
	}
	generation := "catalog-generation"
	scope := matching.Digest(settings.MatchingPipeline, settings.QualificationVersion, generation)
	ctx := t.Context()
	db := store.db
	var previous struct {
		tenderListProjectionSettings

		UpdatedAt time.Time `db:"updated_at"`
	}
	restoreErr := db.GetContext(ctx, &previous, `
		SELECT fingerprint,qualification_version,index_name,matching_pipeline,matching_scope,prepared,updated_at
		FROM procurement_list_projection WHERE singleton
	`)
	require.True(t, restoreErr == nil || errors.Is(restoreErr, sql.ErrNoRows), "%v", restoreErr)
	t.Cleanup(func() {
		cleanupTenderReadData(t, store, key.Source)
		cleanupCtx := context.Background()
		_, err := db.ExecContext(cleanupCtx, "DELETE FROM catalog_search_index WHERE name=$1", settings.Index)
		require.NoError(t, err)
		if errors.Is(restoreErr, sql.ErrNoRows) {
			_, err = db.ExecContext(
				cleanupCtx,
				"DELETE FROM procurement_list_projection WHERE singleton AND index_name=$1",
				settings.Index,
			)
		} else {
			_, err = db.ExecContext(cleanupCtx, `
				UPDATE procurement_list_projection SET
					fingerprint=$1,qualification_version=$2,index_name=$3,matching_pipeline=$4,matching_scope=$5,
					prepared=$6,updated_at=$7 WHERE singleton AND index_name=$8
			`, previous.Fingerprint, previous.QualificationVersion, previous.Index, previous.MatchingPipeline,
				previous.MatchingScope, previous.Prepared, previous.UpdatedAt, settings.Index)
		}
		require.NoError(t, err)
	})
	_, err := db.ExecContext(ctx, `
		INSERT INTO procurement(source,external_id,number,summary,status,analysis_pending,card_hash)
		VALUES ($1,$2,'1','{}','open',false,'card')
	`, key.Source, key.ExternalID)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `
		INSERT INTO catalog_search_index(name,attempt,lease_until,generation,document_count,completed_at)
		VALUES ($1,'test',now(),$2,1,now())
	`, settings.Index, generation)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `
		INSERT INTO procurement_qualification(source,external_id,input_version,pipeline_version,admission)
		VALUES ($1,$2,'input',$3,$4::JSONB)
	`, key.Source, key.ExternalID, settings.QualificationVersion, `[
		{"lotId":"1","state":"admitted","selection":"full","needsReview":true},
		{"lotId":"2","state":"admitted","selection":"full","needsReview":true}
	]`)
	require.NoError(t, err)
	version := matching.Digest("input", settings.QualificationVersion, generation, settings.MatchingPipeline)
	for _, lot := range []string{"1", "2"} {
		_, err = db.ExecContext(ctx, `
			INSERT INTO procurement_list_unit
				(source,external_id,lot,public_source,number,title,customer,deadline_unix_nano,search_text,
				 source_sort,title_sort,customer_sort,contract_format,admission_state,list_software_verdict,list_nmc_state)
			VALUES ($1,$2,$3,$1,'1','Title','Customer',$4,'','\\x00','\\x00','\\x00','unknown','admitted','yes','known')
		`, key.Source, key.ExternalID, lot, now.Add(time.Hour).UnixNano())
		require.NoError(t, err)
		_, err = db.ExecContext(ctx, `
			INSERT INTO procurement_match(source,external_id,lot,version,scope) VALUES ($1,$2,$3,$4,$5)
		`, key.Source, key.ExternalID, lot, version, scope)
		require.NoError(t, err)
		_, err = db.ExecContext(ctx, `
			INSERT INTO procurement_match_work(source,external_id,lot,unit,input,output,done)
			VALUES ($1,$2,$3,'','{}','{"complete":true}',true),
			       ($1,$2,$3,'1','{}','{"state":"no_match"}',true)
		`, key.Source, key.ExternalID, lot)
		require.NoError(t, err)
	}
	_, err = db.ExecContext(ctx, `
		UPSERT INTO procurement_list_projection
			(singleton,fingerprint,qualification_version,index_name,matching_pipeline,matching_scope,prepared)
		VALUES (true,$1,$2,$3,$4,$5,true)
	`, tenderListSettingsFingerprint(settings.QualificationVersion, scope),
		settings.QualificationVersion, settings.Index, settings.MatchingPipeline, scope)
	require.NoError(t, err)
	require.NoError(t, store.RebuildTenderListProjection(ctx, key))
	request := entities.TenderListPageRequest{
		Sources: []string{key.Source}, PageSize: 1, Now: now,
		QualificationVersion: settings.QualificationVersion, MatchingScope: scope,
	}
	page, err := store.ReadTenderListPage(ctx, request)
	require.NoError(t, err)
	require.Len(t, page.Keys, 1)
	require.Equal(t, entities.TenderProductsNotFound, page.ProductStates[key])
	require.NotEmpty(t, page.NextPageToken)

	request.HideUnmatchedProducts = true
	page, err = store.ReadTenderListPage(ctx, request)
	require.NoError(t, err)
	require.Empty(t, page.Keys)
	count, err := store.CountTenderList(ctx, request)
	require.NoError(t, err)
	require.Zero(t, count)

	newGeneration := "next-catalog-generation"
	newScope := matching.Digest(settings.MatchingPipeline, settings.QualificationVersion, newGeneration)
	newVersion := matching.Digest("input", settings.QualificationVersion, newGeneration, settings.MatchingPipeline)
	_, err = db.ExecContext(ctx, "UPDATE catalog_search_index SET generation=$2 WHERE name=$1",
		settings.Index, newGeneration)
	require.NoError(t, err)
	_, err = db.ExecContext(
		ctx, "UPDATE procurement_match SET scope=$3,version=$4 WHERE (source,external_id)=($1,$2)",
		key.Source, key.ExternalID, newScope, newVersion,
	)
	require.NoError(t, err)
	needed, err := store.PrepareTenderListProjection(ctx, settings, false, false)
	require.NoError(t, err)
	require.False(t, needed)
	request.MatchingScope = newScope
	page, err = store.ReadTenderListPage(ctx, request)
	require.NoError(t, err)
	require.Len(t, page.Keys, 1)
	require.Equal(t, entities.TenderProductsNotCalculated, page.ProductStates[key])
	count, err = store.CountTenderList(ctx, request)
	require.NoError(t, err)
	require.EqualValues(t, 2, count)

	require.NoError(t, store.RefreshTenderProducts(ctx, settings.Index))
	count, err = store.CountTenderList(ctx, request)
	require.NoError(t, err)
	require.Zero(t, count)

	require.NoError(t, store.BeginIndex(ctx, settings.Index, "rebuild", time.Now().Add(time.Minute)))
	require.NoError(t, store.RebuildTenderListProjection(ctx, key))
	require.NoError(t, store.FinishIndex(ctx, settings.Index, "rebuild", newGeneration, 1))
	count, err = store.CountTenderList(ctx, request)
	require.NoError(t, err)
	require.EqualValues(t, 2, count)
	require.NoError(t, store.RefreshTenderProducts(ctx, settings.Index))
	count, err = store.CountTenderList(ctx, request)
	require.NoError(t, err)
	require.Zero(t, count)

	_, err = db.ExecContext(ctx,
		"UPDATE procurement_qualification SET input_version='changed' WHERE source=$1", key.Source,
	)
	require.NoError(t, err)
	require.NoError(t, store.RebuildTenderListProjection(ctx, key))

	page, err = store.ReadTenderListPage(ctx, request)
	require.NoError(t, err)
	require.Len(t, page.Keys, 1)
	require.Equal(t, entities.TenderProductsNotCalculated, page.ProductStates[key])
	require.NotEmpty(t, page.NextPageToken)
	count, err = store.CountTenderList(ctx, request)
	require.NoError(t, err)
	require.EqualValues(t, 2, count)

	request.PageToken = page.NextPageToken
	request.HideUnmatchedProducts = false
	_, err = store.ReadTenderListPage(ctx, request)
	require.ErrorIs(t, err, storage.ErrInvalidPageToken)
}
