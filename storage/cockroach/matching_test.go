package cockroach

import (
	"context"
	"crypto/rand"
	"encoding/json"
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

func TestScheduleMatchPreservesFactsForSameInputAndResetsChangedInput(t *testing.T) {
	db := procurementTestStore(t)
	ctx := t.Context()
	key := entities.ProcurementKey{Source: "schedule-idempotent-" + rand.Text(), ExternalID: "1"}
	deadline := time.Now().Add(24 * time.Hour)
	summary := entities.ProcurementSummary{
		Key: key, Number: "1", Title: "Software", Status: entities.ProcurementStatusOpen, Deadline: &deadline,
	}
	data, err := json.Marshal(summary)
	require.NoError(t, err)
	_, err = db.db.ExecContext(ctx, `
		INSERT INTO procurement(source,external_id,number,summary,status,analysis_pending)
		VALUES($1,$2,'1',$3::JSONB,'open',false)
	`, key.Source, key.ExternalID, string(data))
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.db.ExecContext(context.Background(),
			"DELETE FROM procurement WHERE (source,external_id)=($1,$2)", key.Source, key.ExternalID)
	})
	require.NoError(t, db.saveTenderListSummaryUnit(ctx, summary))
	_, err = db.db.ExecContext(ctx, `
		INSERT INTO procurement_qualification(source,external_id,input_version,pipeline_version,admission)
		VALUES($1,$2,'input-1','qualification-v1','[]'::JSONB)
	`, key.Source, key.ExternalID)
	require.NoError(t, err)
	match := entities.MatchKey{ProcurementKey: key, Version: "match-1", Scope: "scope"}
	require.NoError(t, db.ScheduleMatch(ctx, match))
	_, err = db.db.ExecContext(ctx, `
		UPDATE procurement_list_unit SET payment_kind='prepay',payment_days=5
		WHERE (source,external_id,lot)=($1,$2,'')
	`, key.Source, key.ExternalID)
	require.NoError(t, err)

	require.NoError(t, db.ScheduleMatch(ctx, match))
	var facts struct {
		InputVersion string `db:"match_input_version"`
		PaymentKind  string `db:"payment_kind"`
		PaymentDays  *int   `db:"payment_days"`
	}
	require.NoError(t, db.db.GetContext(ctx, &facts, `
		SELECT match_input_version,payment_kind,payment_days FROM procurement_list_unit
		WHERE (source,external_id,lot)=($1,$2,'')
	`, key.Source, key.ExternalID))
	require.Equal(t, "input-1", facts.InputVersion)
	require.Equal(t, "prepay", facts.PaymentKind)
	require.Equal(t, 5, *facts.PaymentDays)

	_, err = db.db.ExecContext(ctx, `
		UPDATE procurement_qualification SET input_version='input-2' WHERE (source,external_id)=($1,$2)
	`, key.Source, key.ExternalID)
	require.NoError(t, err)
	match.Version = "match-2"
	require.NoError(t, db.ScheduleMatch(ctx, match))
	require.NoError(t, db.db.GetContext(ctx, &facts, `
		SELECT match_input_version,payment_kind,payment_days FROM procurement_list_unit
		WHERE (source,external_id,lot)=($1,$2,'')
	`, key.Source, key.ExternalID))
	require.Equal(t, "input-2", facts.InputVersion)
	require.Equal(t, "unknown", facts.PaymentKind)
	require.Nil(t, facts.PaymentDays)
}
