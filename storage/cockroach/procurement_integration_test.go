package cockroach

import (
	"context"
	"crypto/rand"
	"log/slog"
	"os"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/jmoiron/sqlx"
	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/storage"
)

func procurementTestStore(t *testing.T) *Storage {
	t.Helper()

	dsn := os.Getenv("TEST_CRDB_DSN")
	if dsn == "" {
		t.Skip("set TEST_CRDB_DSN to an isolated, migrated CockroachDB database")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	db, err := sqlx.ConnectContext(ctx, "pgx", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	return New(slog.Default(), db)
}

func TestConcurrentProcurementPollClaimsSingleSource(t *testing.T) {
	db := procurementTestStore(t)
	id := "test-" + rand.Text()

	results := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := db.BeginProcurementPoll(t.Context(), id, entities.ProcurementPollBootstrap)
			results <- err
		}()
	}
	first, second := <-results, <-results
	if first == nil {
		require.ErrorIs(t, second, storage.ErrPollActive)
	} else {
		require.NoError(t, second)
		require.ErrorIs(t, first, storage.ErrPollActive)
	}
}

func TestStaleProcurementPollCannotAdvanceWatermark(t *testing.T) {
	db := procurementTestStore(t)
	ctx := t.Context()
	id := "test-" + rand.Text()
	stale, err := db.BeginProcurementPoll(ctx, id, entities.ProcurementPollBootstrap)
	require.NoError(t, err)
	_, err = db.db.ExecContext(
		ctx,
		"UPDATE procurement_source_state SET lease_until = now() - '1s'::INTERVAL WHERE source = $1",
		id,
	)
	require.NoError(t, err)

	fresh, err := db.BeginProcurementPoll(ctx, id, entities.ProcurementPollBootstrap)
	require.NoError(t, err)
	require.NotEqual(t, stale.Token, fresh.Token)
	require.ErrorIs(
		t,
		db.SaveProcurementListPage(ctx, stale, entities.ProcurementListObservation{}),
		storage.ErrStaleLease,
	)
	require.ErrorIs(t, db.FinishProcurementPoll(ctx, stale, true), storage.ErrStaleLease)
	require.NoError(t, db.FinishProcurementPoll(ctx, fresh, true))

	next, err := db.BeginProcurementPoll(ctx, id, entities.ProcurementPollIncremental)
	require.NoError(t, err)
	require.WithinDuration(t, fresh.StartedAt, *next.CompletedThrough, time.Microsecond)
}

func TestStaleClaimCannotComplete(t *testing.T) {
	db := procurementTestStore(t)
	ctx := t.Context()
	id := "test-" + rand.Text()
	poll, err := db.BeginProcurementPoll(ctx, id, entities.ProcurementPollBootstrap)
	require.NoError(t, err)
	key := entities.ProcurementKey{Source: id, ExternalID: "known"}
	summary := entities.ProcurementSummary{Key: key, Number: "known", Status: entities.ProcurementStatusOpen}
	require.NoError(t, db.SaveProcurementListPage(ctx, poll, entities.ProcurementListObservation{
		Records: []entities.ProcurementSummary{summary},
	}))

	claims, err := db.ClaimProcurementWork(ctx, entities.ProcurementStageCard, 1)
	require.NoError(t, err)
	require.Len(t, claims, 1)
	stale := claims[0]
	_, err = db.db.ExecContext(
		ctx,
		"UPDATE procurement_work SET lease_until = now() - '1s'::INTERVAL WHERE source = $1",
		id,
	)
	require.NoError(t, err)

	claims, err = db.ClaimProcurementWork(ctx, entities.ProcurementStageCard, 1)
	require.NoError(t, err)
	require.Len(t, claims, 1)
	require.NotEqual(t, stale.Token, claims[0].Token)
	card := entities.ProcurementCard{ProcurementSummary: summary, AttachmentsComplete: true}
	require.ErrorIs(t, db.SaveProcurementCard(ctx, stale, card), storage.ErrStaleLease)
	require.NoError(t, db.SaveProcurementCard(ctx, claims[0], card))
}
