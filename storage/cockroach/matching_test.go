package cockroach

import (
	"context"
	"crypto/rand"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/storage"
)

func TestMatchingClaimFence(t *testing.T) {
	db := procurementTestStore(t)
	ctx := t.Context()
	key := entities.ProcurementKey{Source: "test-" + rand.Text(), ExternalID: "one"}
	root := entities.MatchKey{ProcurementKey: key, Lot: "lot1", Scope: key.Source, Version: "v1"}
	require.NoError(t, db.ScheduleMatch(ctx, root))
	t.Cleanup(func() { require.NoError(t, db.PruneMatches(context.Background(), key, nil)) })
	_, err := db.db.ExecContext(
		ctx,
		`UPDATE procurement_match_work SET retry_at='2001-01-01' WHERE source=$1 AND external_id=$2`,
		key.Source,
		key.ExternalID,
	)
	require.NoError(t, err)
	claim, err := db.ClaimMatch(ctx, key.Source, time.Minute)
	require.NoError(t, err)
	require.NotNil(t, claim)
	require.Equal(t, key, claim.ProcurementKey)
	root.Version = "v2"
	require.NoError(t, db.ScheduleMatch(ctx, root))
	require.Error(t, db.CompleteMatch(ctx, *claim, []byte("{}"), nil))
}

func TestMatchingCallBudgetSurvivesReclaim(t *testing.T) {
	db := procurementTestStore(t)
	ctx := t.Context()
	scope := "budget-" + rand.Text()
	k := entities.MatchKey{
		ProcurementKey: entities.ProcurementKey{Source: scope, ExternalID: "1"},
		Lot:            "lot",
		Version:        "v1",
		Scope:          scope,
	}
	_, err := db.db.ExecContext(
		ctx,
		`INSERT INTO procurement(source,external_id,number,summary,status) VALUES($1,'1','1','{}','open')`,
		scope,
	)
	require.NoError(t, err)
	t.Cleanup(func() {
		cleanup := context.Background()
		_ = db.PruneMatches(cleanup, k.ProcurementKey, nil)
		_, _ = db.db.ExecContext(cleanup, "DELETE FROM procurement WHERE source=$1", scope)
	})
	require.NoError(t, db.ScheduleMatch(ctx, k))
	c, err := db.ClaimMatch(ctx, scope, time.Minute)
	require.NoError(t, err)
	require.NotNil(t, c)
	for i := 1; i <= 3; i++ {
		raw, n, e := db.ReserveCall(ctx, *c, "window")
		require.NoError(t, e)
		require.Empty(t, raw)
		require.Equal(t, i, n)
		require.NoError(t, db.FailMatch(ctx, *c, "transient", true, 0))
		c, err = db.ClaimMatch(ctx, scope, time.Minute)
		require.NoError(t, err)
		require.NotNil(t, c)
	}
	_, _, err = db.ReserveCall(ctx, *c, "window")
	require.ErrorIs(t, err, storage.ErrMatchingCallExhausted)
	_, _, err = db.ReserveCall(ctx, *c, "second-window")
	require.NoError(t, err)
	require.NoError(t, db.SaveCall(ctx, *c, "second-window", []byte(`{"valid":true}`)))
	raw, n, e := db.ReserveCall(ctx, *c, "second-window")
	require.NoError(t, e)
	require.JSONEq(t, `{"valid":true}`, string(raw))
	require.Equal(t, 1, n)
}
