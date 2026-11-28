package cockroach

import (
	"context"
	"crypto/rand"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/qualification"
	"git.limits.run/ksg/ai_forge/backend/storage"
)

func TestSubjectFirstRequeueFencesQualificationAndMatching(t *testing.T) {
	db := procurementTestStore(t)
	ctx := t.Context()
	pipeline := "requeue-" + rand.Text()
	key := entities.ProcurementKey{Source: pipeline, ExternalID: "1"}
	const subjectVersion = "subject-v2"
	input := prepareSubjectFirstRequeue(t, db, key, pipeline, subjectVersion)

	entry, status, err := db.PreviewSubjectFirstRequeue(ctx, key, pipeline, subjectVersion)
	require.NoError(t, err)
	require.Equal(t, storage.SubjectFirstRequeueReady, status)
	require.Equal(t, entities.QualificationSubjectFirst, entry.SubjectPath)
	require.Equal(t, input.Version, entry.InputVersion)
	require.NotEmpty(t, entry.AdmissionFingerprint)

	other, status, err := db.PreviewSubjectFirstRequeue(ctx, key, pipeline, "other")
	require.NoError(t, err)
	require.Equal(t, storage.SubjectFirstRequeueUnmarked, status)
	require.Empty(t, other)

	_, err = db.db.ExecContext(ctx, `
		UPDATE procurement_qualification SET lease_token='held', lease_until=now() + INTERVAL '1 minute'
		WHERE (source, external_id)=($1,$2)`, key.Source, key.ExternalID)
	require.NoError(t, err)
	status, err = db.RequeueSubjectFirst(ctx, entry)
	require.NoError(t, err)
	require.Equal(t, storage.SubjectFirstRequeueLeased, status)
	requireAnalysisPending(t, db, key, boolPointer(false))

	_, err = db.db.ExecContext(ctx, `
		UPDATE procurement_qualification SET lease_until=now() - INTERVAL '1 minute',
			admission=jsonb_set(admission, '{0,reason}', '"newer"'::JSONB)
		WHERE (source, external_id)=($1,$2)`, key.Source, key.ExternalID)
	require.NoError(t, err)
	status, err = db.RequeueSubjectFirst(ctx, entry)
	require.NoError(t, err)
	require.Equal(t, storage.SubjectFirstRequeueStale, status)

	entry, status, err = db.PreviewSubjectFirstRequeue(ctx, key, pipeline, subjectVersion)
	require.NoError(t, err)
	require.Equal(t, storage.SubjectFirstRequeueReady, status)
	match := entities.MatchKey{ProcurementKey: key, Lot: "2", Version: "same-version", Scope: pipeline}
	require.NoError(t, db.ScheduleMatch(ctx, match))
	oldMatch, err := db.ClaimMatch(ctx, match.Scope, time.Minute)
	require.NoError(t, err)
	require.NotNil(t, oldMatch)
	completed := entities.MatchKey{ProcurementKey: key, Lot: "3", Version: match.Version, Scope: pipeline + "-done"}
	require.NoError(t, db.ScheduleMatch(ctx, completed))
	done, err := db.ClaimMatch(ctx, completed.Scope, time.Minute)
	require.NoError(t, err)
	require.NotNil(t, done)
	require.NoError(t, db.CompleteMatch(ctx, *done, []byte("{}"), nil))

	status, err = db.RequeueSubjectFirst(ctx, entry)
	require.NoError(t, err)
	require.Equal(t, storage.SubjectFirstRequeueApplied, status)
	requireAnalysisPending(t, db, key, boolPointer(true))
	_, admissions, err := db.ReadQualification(ctx, key, pipeline)
	require.NoError(t, err)
	require.Empty(t, admissions)
	var staleUnits int
	require.NoError(t, db.db.GetContext(ctx, &staleUnits, `
		SELECT count(*) FROM procurement_list_unit WHERE (source, external_id)=($1,$2)
		AND (admission_state IS NOT NULL OR match_input_version IS NOT NULL)`, key.Source, key.ExternalID))
	require.Zero(t, staleUnits)
	require.ErrorIs(t, db.CompleteMatch(ctx, *oldMatch, []byte("{}"), nil), storage.ErrStaleLease)
	require.ErrorIs(t, db.SaveQualification(ctx, input, nil, nil), storage.ErrStaleQualification)

	status, err = db.RequeueSubjectFirst(ctx, entry)
	require.NoError(t, err)
	require.Equal(t, storage.SubjectFirstRequeueUnmarked, status)
	next, err := db.ClaimQualification(ctx, pipeline)
	require.NoError(t, err)
	require.NotNil(t, next)
	require.Equal(t, entry.InputVersion, next.Version)
	require.Equal(t, 1, next.Attempts)
	require.ErrorIs(t, db.SaveQualification(ctx, input, nil, nil), storage.ErrStaleQualification)
	control := []entities.QualificationAdmission{
		{LotID: "2", State: entities.QualificationAdmitted, Selection: entities.QualificationFull},
		{LotID: "3", State: entities.QualificationAdmitted, Selection: entities.QualificationFull},
	}
	require.NoError(t, db.SaveQualification(ctx, *next, control, nil))
	require.NoError(t, db.ScheduleMatch(ctx, match))
	newMatch, err := db.ClaimMatch(ctx, match.Scope, time.Minute)
	require.NoError(t, err)
	require.NotNil(t, newMatch)
	require.NotEqual(t, oldMatch.Token, newMatch.Token)
	require.NoError(t, db.ScheduleMatch(ctx, completed))
	fresh, err := db.ClaimMatch(ctx, completed.Scope, time.Minute)
	require.NoError(t, err)
	require.NotNil(t, fresh, "a completed matching result on the same version must not be reused")
	require.NotEqual(t, done.Token, fresh.Token)
}

func TestSubjectFirstRequeueRechecksStatusAndInput(t *testing.T) {
	db := procurementTestStore(t)
	for name, tc := range map[string]struct {
		query string
		want  storage.SubjectFirstRequeueStatus
	}{
		"closed": {
			"UPDATE procurement SET status='closed' WHERE (source,external_id)=($1,$2)",
			storage.SubjectFirstRequeueClosed,
		},
		"awaiting open": {
			"UPDATE procurement SET status='awaiting_open' WHERE (source,external_id)=($1,$2)",
			storage.SubjectFirstRequeueWaiting,
		},
		"changed input": {
			`UPDATE procurement_card_version SET card=jsonb_set(card,'{title}','"Обновлённый предмет"'::JSONB)
			WHERE (source,external_id)=($1,$2)`,
			storage.SubjectFirstRequeueStale,
		},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			pipeline := "requeue-state-" + rand.Text()
			key := entities.ProcurementKey{Source: pipeline, ExternalID: "1"}
			const version = "subject-v2"
			prepareSubjectFirstRequeue(t, db, key, pipeline, version)
			entry, status, err := db.PreviewSubjectFirstRequeue(ctx, key, pipeline, version)
			require.NoError(t, err)
			require.Equal(t, storage.SubjectFirstRequeueReady, status)
			_, err = db.db.ExecContext(ctx, tc.query, key.Source, key.ExternalID)
			require.NoError(t, err)
			status, err = db.RequeueSubjectFirst(ctx, entry)
			require.NoError(t, err)
			require.Equal(t, tc.want, status)
		})
	}
}

func prepareSubjectFirstRequeue(
	t *testing.T, db *Storage, key entities.ProcurementKey, pipeline, subjectVersion string,
) entities.QualificationInput {

	t.Helper()
	ctx := t.Context()
	_, err := db.db.ExecContext(ctx, `
		INSERT INTO procurement (source, external_id, number, summary, status)
		VALUES ($1, $2, '1', '{"status":"open","title":"Бумага"}'::JSONB, 'open')`, key.Source, key.ExternalID)
	require.NoError(t, err)
	t.Cleanup(func() { cleanupTenderReadData(t, db, key.Source) })
	card := entities.ProcurementCard{
		ProcurementSummary: entities.ProcurementSummary{
			Key: key, Number: "1", Title: "Предмет закупки", Status: entities.ProcurementStatusOpen,
		},
		Lots: []entities.ProcurementLot{
			{ID: "1", Subject: "Бумага"},
			{ID: "2", Subject: "ПО"},
			{ID: "3", Subject: "ПО"},
		},
		Properties: map[string]string{"подача по лотам": "по отдельным лотам"},
	}
	cardVersion, payload, err := encodeCard(card)
	require.NoError(t, err)
	_, err = db.saveCardVersion(ctx, key, card, cardVersion, payload)
	require.NoError(t, err)
	require.NoError(t, db.RunInTx(ctx, func(ctx context.Context) error {
		input, loadErr := db.qualificationInput(ctx, key, pipeline)
		if loadErr != nil {
			return loadErr
		}
		return db.scheduleQualificationInput(ctx, input)
	}))
	input, err := db.ClaimQualification(ctx, pipeline)
	require.NoError(t, err)
	require.NotNil(t, input)
	require.Equal(t, key, input.Key)
	saved := []entities.QualificationAdmission{
		{
			LotID: "1", State: entities.QualificationExcluded, Selection: entities.QualificationNone,
			Conditions: []entities.QualificationCheck{{
				Code: entities.QualificationSoftware, Verdict: entities.QualificationNo,
				Path: entities.QualificationSubjectFirst, SubjectVersion: subjectVersion,
			}},
		},
		{LotID: "2", State: entities.QualificationAdmitted, Selection: entities.QualificationFull},
		{LotID: "3", State: entities.QualificationAdmitted, Selection: entities.QualificationFull},
	}
	require.NoError(t, db.SaveQualification(ctx, *input, saved, nil))
	return *input
}

func TestSubjectFirstCanaryHashMatchesCockroach(t *testing.T) {
	db := procurementTestStore(t)
	keys := []entities.ProcurementKey{
		{Source: "tektorg", ExternalID: "963717"},
		{Source: "roseltorg", ExternalID: "B1311261425549/1"},
		{Source: "bidzaar", ExternalID: "01a20d87-ed05-7194-810a-6367dbfc73b9"},
		{Source: "test", ExternalID: "закупка-№42"},
		{Source: "test", ExternalID: "a:b"},
	}
	require.NoError(t, db.RunInReadTx(t.Context(), func(ctx context.Context) error {
		for _, key := range keys {
			var group int
			if err := db.connection(ctx).GetContext(ctx, &group,
				"SELECT fnv32a($1::STRING || ':' || $2::STRING) % 100", key.Source, key.ExternalID); err != nil {
				return err
			}
			require.Equal(t, qualification.CanaryGroup(key), group, key)
		}
		return nil
	}))
}
