package cockroach

import (
	"context"
	"crypto/rand"
	"sync"
	"testing"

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

	require.NoError(t, db.ScheduleQualification(ctx, version, 100))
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

	saved := []entities.QualificationAdmission{{State: entities.QualificationAdmitted, Selection: entities.QualificationFull}}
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
