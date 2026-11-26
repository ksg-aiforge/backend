package cockroach

import (
	"context"
	"crypto/rand"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/storage"
)

func TestQualificationLeaseAndStaleResult(t *testing.T) {
	db := procurementTestStore(t)
	ctx := t.Context()
	source := "qualification-" + rand.Text()
	version := "v1-" + rand.Text()
	key := entities.ProcurementKey{Source: source, ExternalID: "1"}
	_, err := db.db.ExecContext(ctx, `
		INSERT INTO procurement (source, external_id, number, summary, status)
		VALUES ($1, $2, '1', '{"status":"open","title":"Лицензия ПО"}'::JSONB, 'open')
	`, key.Source, key.ExternalID)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.db.ExecContext(context.Background(), "DELETE FROM procurement WHERE source=$1 AND external_id=$2",
			key.Source, key.ExternalID)
	})

	require.NoError(t, db.RunInTx(ctx, func(txCtx context.Context) error {
		input, loadErr := db.qualificationInput(txCtx, key, version)
		if loadErr != nil {
			return loadErr
		}
		return db.scheduleQualificationInput(txCtx, input)
	}))
	var claims [2]*entities.QualificationInput
	var errs [2]error
	var group sync.WaitGroup
	for i := range claims {
		group.Go(func() { claims[i], errs[i] = db.ClaimQualification(ctx, version) })
	}
	group.Wait()
	require.NoError(t, errs[0])
	require.NoError(t, errs[1])
	input := claims[0]
	if input == nil {
		input = claims[1]
	} else {
		require.Nil(t, claims[1])
	}
	require.NotNil(t, input)
	require.Equal(t, key, input.Key)

	saved := []entities.QualificationAdmission{
		{LotID: "lot-1", State: entities.QualificationAdmitted, Selection: entities.QualificationFull},
		{
			LotID: "lot-2", State: entities.QualificationReview, Selection: entities.QualificationNone,
			EvaluationState: entities.QualificationEvaluationCurrent,
			Reason:          "Опубликованные сведения о НМЦ расходятся.",
			Conditions: []entities.QualificationCheck{
				{
					Code: entities.QualificationSoftware, Verdict: entities.QualificationYes,
					Note: "В извещении указана лицензия.",
				},
				{
					Code: entities.QualificationNMC, Verdict: entities.QualificationUnknown,
					ReasonCode: entities.QualificationConflictingEvidence,
					Note:       "Опубликованные сведения о НМЦ расходятся.",
					Evidence: []entities.QualificationEvidence{
						{
							Source:  "notice.docx",
							FileID:  "file-2",
							Version: "version-2",
							LotID:   "lot-2",
							Quote:   "НМЦ: 900 000 руб.",
						},
					},
				},
				{Code: entities.QualificationSubmission, Verdict: entities.QualificationYes, Note: "Достаточно КП."},
				{Code: entities.QualificationSMB, Verdict: entities.QualificationYes, Note: "Участие открыто."},
			},
		},
	}
	require.NoError(t, db.SaveQualification(ctx, *input, saved, nil))
	_, current, err := db.ReadQualification(ctx, key, version)
	require.NoError(t, err)
	require.Equal(t, saved, current)
	_, current, err = db.ReadQualification(ctx, key, version+"-new")
	require.NoError(t, err)
	require.Empty(t, current)

	_, err = db.db.ExecContext(ctx, "UPDATE procurement SET status='closed' WHERE source=$1 AND external_id=$2",
		key.Source, key.ExternalID)
	require.NoError(t, err)
	require.ErrorIs(t, db.SaveQualification(ctx, *input, saved, nil), storage.ErrStaleQualification)
	_, current, err = db.ReadQualification(ctx, key, version)
	require.NoError(t, err)
	require.Empty(t, current)
}

func TestQualificationInvalidatedWhileCardRefreshes(t *testing.T) {
	db := procurementTestStore(t)
	ctx := t.Context()
	key := entities.ProcurementKey{Source: "qualification-" + rand.Text(), ExternalID: "1"}
	card := entities.ProcurementCard{
		ProcurementSummary: entities.ProcurementSummary{
			Key: key, Number: "1", Status: entities.ProcurementStatusOpen,
		},
	}
	require.NoError(t, db.saveSummary(ctx, card.ProcurementSummary, time.Time{}))
	t.Cleanup(func() {
		_, _ = db.db.ExecContext(context.Background(), "DELETE FROM procurement WHERE source=$1 AND external_id=$2",
			key.Source, key.ExternalID)
	})
	_, err := db.db.ExecContext(ctx, "DELETE FROM procurement_work WHERE source = $1", key.Source)
	require.NoError(t, err)
	version, data, err := encodeCard(card)
	require.NoError(t, err)
	_, err = db.saveCardVersion(ctx, key, card, version, data)
	require.NoError(t, err)

	pipeline := "v1-" + rand.Text()
	snapshot, err := db.qualificationInput(ctx, key, pipeline)
	require.NoError(t, err)
	require.Equal(t, version, snapshot.CardVersion)
	require.NoError(t, db.scheduleQualificationInput(ctx, snapshot))
	abandoned, err := db.ClaimQualification(ctx, pipeline)
	require.NoError(t, err)
	require.NotNil(t, abandoned)
	_, err = db.db.ExecContext(ctx, `
		UPDATE procurement_qualification SET lease_until = $2 WHERE source = $1
	`, key.Source, time.Now().Add(-time.Minute))
	require.NoError(t, err)
	lease, err := db.ClaimQualification(ctx, pipeline)
	require.NoError(t, err)
	require.NotNil(t, lease)
	require.NotEqual(t, abandoned.LeaseToken, lease.LeaseToken)

	saved := []entities.QualificationAdmission{
		{State: entities.QualificationAdmitted, Selection: entities.QualificationFull},
	}
	require.ErrorIs(t, db.SaveQualification(ctx, *abandoned, saved, nil), storage.ErrStaleQualification)
	require.NoError(t, db.SaveQualification(ctx, *lease, saved, nil))
	require.NoError(t, db.scheduleQualificationInput(ctx, snapshot))
	unchecked, err := db.ClaimQualification(ctx, pipeline)
	require.NoError(t, err)
	require.Nil(t, unchecked)

	card.Title = "Изменённая закупка"
	require.NoError(t, db.saveSummary(ctx, card.ProcurementSummary, time.Time{}))
	pending, admissions, err := db.ReadQualification(ctx, key, pipeline)
	require.NoError(t, err)
	require.Empty(t, admissions)
	require.Empty(t, pending.CardVersion)
	require.Equal(t, card.Title, pending.Card.Title)
}
