package cockroach

import (
	"crypto/rand"
	"git.limits.run/ksg/ai_forge/backend/entities"
	"github.com/stretchr/testify/require"
	"testing"
	"time"
)

func TestMatchingClaimFence(t *testing.T) {
	db := procurementTestStore(t)
	ctx := t.Context()
	key := entities.ProcurementKey{Source: "test-" + rand.Text(), ExternalID: "one"}
	root := entities.MatchKey{ProcurementKey: key, Lot: "lot1", Version: "v1"}
	require.NoError(t, db.ScheduleMatch(ctx, root))
	claim, err := db.ClaimMatch(ctx, time.Minute)
	require.NoError(t, err)
	require.NotNil(t, claim)
	root.Version = "v2"
	require.NoError(t, db.ScheduleMatch(ctx, root))
	require.Error(t, db.CompleteMatch(ctx, *claim, []byte("{}"), nil))
}
