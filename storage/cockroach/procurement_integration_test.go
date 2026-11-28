package cockroach

import (
	"bytes"
	"context"
	"crypto/rand"
	"log/slog"
	"net/url"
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

func TestAnalysisPendingTracksMeaningfulSummaryChanges(t *testing.T) {
	db := procurementTestStore(t)
	ctx := t.Context()
	key := entities.ProcurementKey{Source: "analysis-" + rand.Text(), ExternalID: "1"}
	published := time.Now().UTC().Add(-time.Hour)
	updated := published
	summary := entities.ProcurementSummary{
		Key: key, Number: "1", Title: "Software", Status: entities.ProcurementStatusOpen,
		PublishedAt: &published, UpdatedAt: &updated,
	}
	t.Cleanup(func() {
		_, _ = db.db.ExecContext(context.Background(), "DELETE FROM procurement_work WHERE source=$1", key.Source)
		_, _ = db.db.ExecContext(context.Background(), "DELETE FROM procurement WHERE source=$1", key.Source)
	})

	require.NoError(t, db.saveSummary(ctx, summary, time.Time{}))
	requireAnalysisPending(t, db, key, boolPointer(true))
	require.NoError(t, db.setTenderAnalysisPending(ctx, key, false))

	observedLater := updated.Add(time.Minute)
	summary.UpdatedAt = &observedLater
	require.NoError(t, db.saveSummary(ctx, summary, time.Time{}))
	requireAnalysisPending(t, db, key, boolPointer(false))

	summary.Title = "Changed software"
	require.NoError(t, db.saveSummary(ctx, summary, time.Time{}))
	requireAnalysisPending(t, db, key, boolPointer(true))
}

func TestTenderSourceHealthFollowsLastListAttempt(t *testing.T) {
	db := procurementTestStore(t)
	ctx := t.Context()
	id := "source-health-" + rand.Text()
	t.Cleanup(func() {
		for _, table := range []string{"procurement_work", "procurement", "procurement_source_state"} {
			_, err := db.db.ExecContext(context.Background(), "DELETE FROM "+table+" WHERE source=$1", id)
			require.NoError(t, err)
		}
	})
	start := func() entities.ProcurementPoll {
		t.Helper()
		poll, err := db.BeginProcurementPoll(ctx, id, entities.ProcurementPollIncremental)
		require.NoError(t, err)
		return poll
	}
	state := func() entities.ProcurementSourceReadState {
		t.Helper()
		states, err := db.ReadTenderSourceStates(ctx)
		require.NoError(t, err)
		for _, row := range states {
			if row.Source == id {
				return row
			}
		}
		t.Fatal("missing source health")
		return entities.ProcurementSourceReadState{}
	}
	initial := start()
	require.WithinDuration(t, time.Unix(0, 0), state().UpdatedAt, time.Microsecond)
	key := entities.ProcurementKey{Source: id, ExternalID: "one"}
	require.NoError(t, db.saveSummary(ctx, entities.ProcurementSummary{
		Key: key, Status: entities.ProcurementStatusOpen,
	}, time.Time{}))
	var lastSeen time.Time
	require.NoError(t, db.db.GetContext(ctx, &lastSeen,
		"SELECT last_seen FROM procurement WHERE source=$1 AND external_id=$2", id, key.ExternalID))
	require.WithinDuration(t, lastSeen, state().UpdatedAt, time.Microsecond)
	require.NoError(t, db.FinishProcurementPoll(ctx, initial, entities.ProcurementPollResult{Complete: true}))
	require.Empty(t, state().Error)

	_, err := db.db.ExecContext(ctx, `
		UPDATE procurement_work SET last_error='http_404', retry_at=NULL
		WHERE source=$1 AND stage='card'
	`, id)
	require.NoError(t, err)

	failed := start()
	require.NoError(t, db.FinishProcurementPoll(ctx, failed, entities.ProcurementPollResult{ErrorCode: "http_503"}))
	require.Equal(t, "http_503", state().Error)
	interrupted := start()
	require.Equal(t, "http_503", state().Error)
	require.NoError(t, db.FinishProcurementPoll(ctx, interrupted, entities.ProcurementPollResult{Interrupted: true}))
	require.Equal(t, "http_503", state().Error)

	shortPoll := start()
	require.NoError(t, db.FinishProcurementPoll(ctx, shortPoll, entities.ProcurementPollResult{}))
	recovered := state()
	require.Empty(t, recovered.Error)
	require.WithinDuration(t, initial.StartedAt, recovered.UpdatedAt, time.Microsecond)
	require.ErrorIs(t, db.FinishProcurementPoll(
		ctx, failed, entities.ProcurementPollResult{ErrorCode: "http_503"},
	), storage.ErrStaleLease)
	require.Empty(t, state().Error)
	var savedError string
	require.NoError(t, db.db.GetContext(ctx, &savedError,
		"SELECT last_error FROM procurement_work WHERE source=$1 AND stage='card'", id))
	require.Equal(t, "http_404", savedError)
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
	require.NoError(t, db.SaveProcurementListPage(ctx, stale, entities.ProcurementListObservation{}))
	_, err = db.db.ExecContext(
		ctx,
		"UPDATE procurement_source_state SET lease_until = now() - '1s'::INTERVAL WHERE source = $1",
		id,
	)
	require.NoError(t, err)

	fresh, err := db.BeginProcurementPoll(ctx, id, entities.ProcurementPollBootstrap)
	require.NoError(t, err)
	require.NotEqual(t, stale.Token, fresh.Token)
	require.Nil(t, fresh.CompletedThrough)
	require.Empty(t, fresh.Cursor)
	require.ErrorIs(
		t,
		db.SaveProcurementListPage(ctx, stale, entities.ProcurementListObservation{}),
		storage.ErrStaleLease,
	)
	require.ErrorIs(
		t,
		db.FinishProcurementPoll(ctx, stale, entities.ProcurementPollResult{Complete: true}),
		storage.ErrStaleLease,
	)
	require.NoError(t, db.FinishProcurementPoll(ctx, fresh, entities.ProcurementPollResult{Complete: true}))

	next, err := db.BeginProcurementPoll(ctx, id, entities.ProcurementPollIncremental)
	require.NoError(t, err)
	require.WithinDuration(t, fresh.StartedAt, *next.CompletedThrough, time.Microsecond)
}

func TestSaveProcurementListPageRollsBackAfterLeaseTakeover(t *testing.T) {
	store := procurementTestStore(t)
	ctx := t.Context()
	poll, page := seedProcurementPageSave(t, store)
	before := procurementPageSnapshot(t, store, poll.Source)
	release, done, log := startLockedProcurementPageSave(t, store, poll, page)

	claimCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	_, err := store.db.ExecContext(claimCtx, `
		UPDATE procurement_source_state SET lease_until=now()-INTERVAL '1 second'
		WHERE source=$1 AND lease_token=$2
	`, poll.Source, poll.Token)
	require.NoError(t, err)
	fresh, err := store.BeginProcurementPoll(claimCtx, poll.Source, entities.ProcurementPollIncremental)
	require.NoError(t, err)
	require.NotEqual(t, poll.Token, fresh.Token)
	require.Equal(t, "previous", fresh.Cursor)
	require.Equal(t, poll.CompletedThrough, fresh.CompletedThrough)
	select {
	case writerErr := <-done:
		t.Fatalf("old writer finished before the row was released: %v", writerErr)
	default:
	}

	release()
	require.ErrorIs(t, <-done, storage.ErrStaleLease)
	require.Contains(t, log.String(), "retried CockroachDB transaction")
	require.Equal(t, before, procurementPageSnapshot(t, store, poll.Source))
	var state struct {
		Cursor           string     `db:"next_cursor"`
		Token            string     `db:"lease_token"`
		CompletedThrough *time.Time `db:"completed_through"`
	}
	require.NoError(t, store.db.GetContext(ctx, &state, `
		SELECT next_cursor,lease_token,completed_through FROM procurement_source_state WHERE source=$1
	`, poll.Source))
	require.Equal(t, "previous", state.Cursor)
	require.Equal(t, fresh.Token, state.Token)
	require.Equal(t, poll.CompletedThrough, state.CompletedThrough)

	for range 2 {
		require.NoError(t, store.SaveProcurementListPage(ctx, fresh, page))
	}
	after := procurementPageSnapshot(t, store, poll.Source)
	require.Len(t, after["procurement"], 2)
	require.Len(t, after["procurement_list_unit"], 2)
	require.Len(t, after["procurement_work"], 2)
	require.Len(t, after["procurement_observation"], 1)
	require.NoError(t, store.db.GetContext(ctx, &state, `
		SELECT next_cursor,lease_token,completed_through FROM procurement_source_state WHERE source=$1
	`, poll.Source))
	require.Equal(t, page.NextCursor, state.Cursor)
	require.Equal(t, fresh.Token, state.Token)
	require.Equal(t, poll.CompletedThrough, state.CompletedThrough)
}

func TestSaveProcurementListPageFinishesIfLeaseExpiresWithoutTakeover(t *testing.T) {
	store := procurementTestStore(t)
	ctx := t.Context()
	poll, page := seedProcurementPageSave(t, store)
	_, err := store.db.ExecContext(ctx, `
		UPDATE procurement_source_state SET lease_until=now()+INTERVAL '1500 milliseconds' WHERE source=$1
	`, poll.Source)
	require.NoError(t, err)
	release, done, _ := startLockedProcurementPageSave(t, store, poll, page)
	require.Eventually(t, func() bool {
		var expired bool
		queryErr := store.db.GetContext(ctx, &expired, `
			SELECT lease_until <= statement_timestamp() FROM procurement_source_state WHERE source=$1
		`, poll.Source)
		return queryErr == nil && expired
	}, 4*time.Second, 20*time.Millisecond, "lease should expire before releasing the held procurement")

	release()
	require.NoError(t, <-done)
	var state pollRow
	require.NoError(t, store.db.GetContext(ctx, &state, `
		SELECT next_cursor,completed_through FROM procurement_source_state WHERE source=$1
	`, poll.Source))
	require.Equal(t, page.NextCursor, state.Cursor)
	require.Equal(t, poll.CompletedThrough, state.CompletedThrough)

	require.NoError(t, store.FinishProcurementPoll(ctx, poll, entities.ProcurementPollResult{Complete: true}))
	require.NoError(t, store.db.GetContext(ctx, &state, `
		SELECT COALESCE(next_cursor,'') AS next_cursor,completed_through
		FROM procurement_source_state WHERE source=$1
	`, poll.Source))
	require.Empty(t, state.Cursor)
	require.NotNil(t, state.CompletedThrough)
	require.WithinDuration(t, poll.StartedAt, *state.CompletedThrough, time.Microsecond)
}

func seedProcurementPageSave(
	t *testing.T, store *Storage,
) (entities.ProcurementPoll, entities.ProcurementListObservation) {

	t.Helper()
	ctx := t.Context()
	source := "page-save-" + rand.Text()
	t.Cleanup(func() {
		for _, table := range []string{
			"procurement_observation", "procurement_work", "procurement_list_unit", "procurement", "procurement_source_state",
		} {
			_, err := store.db.ExecContext(context.Background(), "DELETE FROM "+table+" WHERE source=$1", source)
			require.NoError(t, err)
		}
	})
	first, err := store.BeginProcurementPoll(ctx, source, entities.ProcurementPollBootstrap)
	require.NoError(t, err)
	require.NoError(t, store.FinishProcurementPoll(ctx, first, entities.ProcurementPollResult{Complete: true}))
	poll, err := store.BeginProcurementPoll(ctx, source, entities.ProcurementPollIncremental)
	require.NoError(t, err)
	require.NoError(t, store.RenewProcurementPoll(ctx, poll))
	deadline := time.Now().UTC().Add(24 * time.Hour)
	held := entities.ProcurementSummary{
		Key:      entities.ProcurementKey{Source: source, ExternalID: "held"},
		Number:   "original",
		Status:   entities.ProcurementStatusOpen,
		Deadline: &deadline,
	}
	require.NoError(t, store.SaveProcurementListPage(ctx, poll, entities.ProcurementListObservation{
		Records: []entities.ProcurementSummary{held}, NextCursor: "previous",
	}))
	added := held
	added.Key.ExternalID, added.Number = "new", "new"
	held.Number = "changed"
	return poll, entities.ProcurementListObservation{
		Records:    []entities.ProcurementSummary{added, held},
		NextCursor: "next",
		Raw:        &entities.ProcurementObject{Key: "synthetic/list", SHA256: fingerprint([]byte("list"))},
	}
}

func startLockedProcurementPageSave(
	t *testing.T, store *Storage, poll entities.ProcurementPoll, page entities.ProcurementListObservation,
) (func(), <-chan error, *bytes.Buffer) {

	t.Helper()
	ctx := t.Context()
	dsn, err := url.Parse(os.Getenv("TEST_CRDB_DSN"))
	require.NoError(t, err)
	query := dsn.Query()
	query.Set("application_name", poll.Source)
	dsn.RawQuery = query.Encode()
	writerDB, err := sqlx.ConnectContext(ctx, "pgx", dsn.String())
	require.NoError(t, err)
	t.Cleanup(func() { _ = writerDB.Close() })
	log := new(bytes.Buffer)
	writer := New(slog.New(slog.NewTextHandler(log, nil)), writerDB)

	holder, err := store.db.BeginTxx(ctx, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = holder.Rollback() })
	_, err = holder.ExecContext(ctx, "SET TRANSACTION PRIORITY HIGH")
	require.NoError(t, err)
	var held string
	require.NoError(t, holder.GetContext(ctx, &held, `
		SELECT number FROM procurement WHERE source=$1 AND external_id='held' FOR UPDATE
	`, poll.Source))

	writerCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	done := make(chan error, 1)
	go func() {
		done <- writer.SaveProcurementListPage(writerCtx, poll, page)
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		_ = holder.Rollback()
		<-done
	})
	require.Eventually(t, func() bool {
		var running bool
		queryErr := store.db.GetContext(ctx, &running, `
			SELECT EXISTS (SELECT 1 FROM [SHOW CLUSTER QUERIES]
			WHERE application_name=$1 AND phase='executing' AND query LIKE 'INSERT INTO procurement(%')
		`, poll.Source)
		return queryErr == nil && running
	}, 4*time.Second, 20*time.Millisecond, "page writer must reach the held procurement row")
	return func() { require.NoError(t, holder.Rollback()) }, done, log
}

func procurementPageSnapshot(t *testing.T, store *Storage, source string) map[string][]string {
	t.Helper()
	snapshot := make(map[string][]string)
	for _, table := range []string{"procurement", "procurement_list_unit", "procurement_work", "procurement_observation"} {
		var rows []string
		require.NoError(t, store.db.SelectContext(t.Context(), &rows,
			"SELECT row_to_json(r)::STRING FROM "+table+" AS r WHERE source=$1 ORDER BY 1", source))
		snapshot[table] = rows
	}
	return snapshot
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

	claims, err := db.ClaimProcurementWork(ctx, entities.ProcurementStageCard, 1, []string{id}, "")
	require.NoError(t, err)
	require.Len(t, claims, 1)
	stale := claims[0]
	_, err = db.db.ExecContext(
		ctx,
		"UPDATE procurement_work SET lease_until = now() - '1s'::INTERVAL WHERE source = $1",
		id,
	)
	require.NoError(t, err)

	claims, err = db.ClaimProcurementWork(ctx, entities.ProcurementStageCard, 1, []string{id}, "")
	require.NoError(t, err)
	require.Len(t, claims, 1)
	require.NotEqual(t, stale.Token, claims[0].Token)
	card := entities.ProcurementCard{ProcurementSummary: summary, AttachmentsComplete: true}
	require.ErrorIs(t, db.SaveProcurementCard(ctx, stale, card), storage.ErrStaleLease)
	require.NoError(t, db.SaveProcurementCard(ctx, claims[0], card))
}

func TestPublicationCutoffAppliesToNewProcurements(t *testing.T) {
	store := procurementTestStore(t)
	ctx := t.Context()
	source := "test-window-" + rand.Text()
	t.Cleanup(func() {
		_, _ = store.db.Exec("DELETE FROM procurement_work WHERE source = $1", source)
		_, _ = store.db.Exec("DELETE FROM procurement WHERE source = $1", source)
		_, _ = store.db.Exec("DELETE FROM procurement_source_state WHERE source = $1", source)
	})
	cutoff := time.Now().UTC().Truncate(time.Second)
	old := cutoff.Add(-time.Second)
	known := entities.ProcurementSummary{
		Key: entities.ProcurementKey{Source: source, ExternalID: "known"}, Number: "known",
		Status: entities.ProcurementStatusOpen, PublishedAt: &old,
	}
	poll, err := store.BeginProcurementPoll(ctx, source, entities.ProcurementPollBootstrap)
	require.NoError(t, err)
	require.NoError(t, store.SaveProcurementListPage(ctx, poll, entities.ProcurementListObservation{
		Records: []entities.ProcurementSummary{known},
	}))

	known.Title, known.PublishedAt = "updated", nil
	newRecord := func(id string, published *time.Time) entities.ProcurementSummary {
		return entities.ProcurementSummary{
			Key: entities.ProcurementKey{Source: source, ExternalID: id}, Number: id,
			Status: entities.ProcurementStatusOpen, PublishedAt: published,
		}
	}
	require.NoError(t, store.SaveProcurementListPage(ctx, poll, entities.ProcurementListObservation{
		PublishedSince: cutoff,
		Records: []entities.ProcurementSummary{
			known, newRecord("old", &old), newRecord("undated", nil), newRecord("boundary", &cutoff),
		},
	}))

	var ids []string
	require.NoError(t, store.db.SelectContext(ctx, &ids,
		"SELECT external_id FROM procurement WHERE source = $1 ORDER BY external_id", source))
	require.Equal(t, []string{"boundary", "known"}, ids)
	require.NoError(t, store.db.SelectContext(ctx, &ids,
		"SELECT external_id FROM procurement_work WHERE source = $1 ORDER BY external_id", source))
	require.Equal(t, []string{"boundary", "known"}, ids)

	var updated bool
	require.NoError(t, store.db.GetContext(ctx, &updated, `
		SELECT summary->>'title' = 'updated' AND (summary->>'publishedAt')::TIMESTAMPTZ = $2
		FROM procurement WHERE source = $1 AND external_id = 'known'
	`, source, old))
	require.True(t, updated)
}

func TestProcurementReconciliationKeepsMissingCardAndPersistsSchedule(t *testing.T) {
	db := procurementTestStore(t)
	ctx := t.Context()
	id := "test-" + rand.Text()
	cutoff := time.Now().UTC().Add(-24 * time.Hour)

	due, err := db.ProcurementReconciliationDue(ctx, id, cutoff)
	require.NoError(t, err)
	require.False(t, due)

	start, err := db.BeginProcurementPoll(ctx, id, entities.ProcurementPollBootstrap)
	require.NoError(t, err)
	key := entities.ProcurementKey{Source: id, ExternalID: "known"}
	record := entities.ProcurementSummary{Key: key, Number: "known", Status: entities.ProcurementStatusOpen}
	require.NoError(t, db.SaveProcurementListPage(ctx, start, entities.ProcurementListObservation{
		Records: []entities.ProcurementSummary{record},
	}))
	require.NoError(t, db.FinishProcurementPoll(ctx, start, entities.ProcurementPollResult{Complete: true}))

	due, err = db.ProcurementReconciliationDue(ctx, id, cutoff)
	require.NoError(t, err)
	require.True(t, due)

	reconcile, err := db.BeginProcurementPoll(ctx, id, entities.ProcurementPollReconcile)
	require.NoError(t, err)
	require.NoError(t, db.SaveProcurementListPage(ctx, reconcile, entities.ProcurementListObservation{}))
	require.NoError(t, db.FinishProcurementPoll(ctx, reconcile, entities.ProcurementPollResult{Complete: true}))

	due, err = db.ProcurementReconciliationDue(ctx, id, cutoff)
	require.NoError(t, err)
	require.False(t, due)

	var status entities.ProcurementStatus
	err = db.db.GetContext(ctx, &status, "SELECT status FROM procurement WHERE source = $1 AND external_id = $2",
		key.Source, key.ExternalID)
	require.NoError(t, err)
	require.Equal(t, entities.ProcurementStatusOpen, status)

	_, err = db.db.ExecContext(ctx, "DELETE FROM procurement_work WHERE source = $1", id)
	require.NoError(t, err)
}

func TestProcurementUnavailableCardRevivedBySameObservation(t *testing.T) {
	db := procurementTestStore(t)
	ctx := t.Context()
	id := "test-" + rand.Text()
	poll, err := db.BeginProcurementPoll(ctx, id, entities.ProcurementPollBootstrap)
	require.NoError(t, err)

	key := entities.ProcurementKey{Source: id, ExternalID: "known"}
	summary := entities.ProcurementSummary{Key: key, Number: "known", Status: entities.ProcurementStatusOpen}
	page := entities.ProcurementListObservation{Records: []entities.ProcurementSummary{summary}}
	require.NoError(t, db.SaveProcurementListPage(ctx, poll, page))

	claims, err := db.ClaimProcurementWork(ctx, entities.ProcurementStageCard, 1, []string{id}, "")
	require.NoError(t, err)
	require.Len(t, claims, 1)
	require.NoError(t, db.FailProcurementWork(ctx, claims[0], entities.ProcurementWorkFailure{Reason: "http_404"}))
	claims, err = db.ClaimProcurementWork(ctx, entities.ProcurementStageCard, 1, []string{id}, "")
	require.NoError(t, err)
	require.Empty(t, claims)

	require.NoError(t, db.SaveProcurementListPage(ctx, poll, page))
	claims, err = db.ClaimProcurementWork(ctx, entities.ProcurementStageCard, 1, []string{id}, "")
	require.NoError(t, err)
	require.Len(t, claims, 1)
	require.Equal(t, key, claims[0].Key)
	require.Equal(t, 1, claims[0].Attempt)
	require.NoError(t, db.SaveProcurementCard(ctx, claims[0], entities.ProcurementCard{ProcurementSummary: summary}))
}

func TestProcurementUnavailableAttachmentRevivedByCardRefresh(t *testing.T) {
	for _, tc := range []struct {
		name, previousURL, currentURL, reason string
	}{
		{
			name:        "temporary unavailable at the same URL",
			previousURL: "https://example.org/spec",
			currentURL:  "https://example.org/spec",
			reason:      "http_404",
		},
		{
			name:        "invalid response replaced with file API URL",
			previousURL: "https://bidzaar.com/app/files/download/a9bf743d-9fa0-41e0-8c68-f2d81ab259dc",
			currentURL:  "https://bidzaar.com/api/filestorage/files/download/a9bf743d-9fa0-41e0-8c68-f2d81ab259dc",
			reason:      "attachment_invalid_content",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := procurementTestStore(t)
			ctx := t.Context()
			id := "test-" + rand.Text()
			poll, err := db.BeginProcurementPoll(ctx, id, entities.ProcurementPollBootstrap)
			require.NoError(t, err)
			key := entities.ProcurementKey{Source: id, ExternalID: "procurement"}
			summary := entities.ProcurementSummary{
				Key: key, Number: "procurement", Status: entities.ProcurementStatusOpen,
			}
			require.NoError(t, db.SaveProcurementListPage(ctx, poll, entities.ProcurementListObservation{
				Records: []entities.ProcurementSummary{summary},
			}))

			due := time.Now().UTC().Add(-time.Second)
			card := entities.ProcurementCard{
				ProcurementSummary:  summary,
				AttachmentsComplete: true,
				RefreshAt:           &due,
				Files: []entities.ProcurementFile{
					{ID: "spec", URL: tc.previousURL, Name: "Specification"},
				},
			}
			saveCard := func() {
				t.Helper()
				claims, claimErr := db.ClaimProcurementWork(ctx, entities.ProcurementStageCard, 1, []string{id}, "")
				require.NoError(t, claimErr)
				require.Len(t, claims, 1)
				require.NoError(t, db.SaveProcurementCard(ctx, claims[0], card))
			}
			saveCard()

			claims, err := db.ClaimProcurementWork(ctx, entities.ProcurementStageAttachment, 1, []string{id}, "")
			require.NoError(t, err)
			require.Len(t, claims, 1)
			stale := claims[0]
			failure := entities.ProcurementWorkFailure{Reason: tc.reason}
			require.NoError(t, db.FailProcurementWork(ctx, stale, failure))

			require.NoError(t, db.EnqueueDueProcurementCards(ctx, id, time.Now().UTC()))
			card.Files[0].URL = tc.currentURL
			saveCard()
			claims, err = db.ClaimProcurementWork(ctx, entities.ProcurementStageAttachment, 1, []string{id}, "")
			require.NoError(t, err)
			require.Len(t, claims, 1)
			require.Equal(t, stale.FileKey, claims[0].FileKey)
			require.Equal(t, tc.currentURL, claims[0].File.URL)
			require.NotEqual(t, stale.Token, claims[0].Token)
			require.ErrorIs(t, db.SaveProcurementAttachment(ctx, claims[0], entities.ProcurementAttachment{}),
				storage.ErrAttachmentNotModifiedWithoutVersion)
			require.NoError(t, db.SaveProcurementAttachment(ctx, claims[0], entities.ProcurementAttachment{
				Object: &entities.ProcurementObject{SHA256: "version", Key: "sha256/version"},
				ETag:   "validator", LastModified: "yesterday",
			}))

			fileKey := claims[0].FileKey
			require.NoError(t, db.enqueueWork(ctx, key, entities.ProcurementStageAttachment, fileKey, false))
			claims, err = db.ClaimProcurementWork(ctx, entities.ProcurementStageAttachment, 1, []string{id}, "")
			require.NoError(t, err)
			require.Len(t, claims, 1)
			require.Equal(t, "validator", claims[0].ETag)
			require.NoError(t, db.SaveProcurementAttachment(ctx, claims[0], entities.ProcurementAttachment{}))

			preview := entities.ProcurementObject{SHA256: "preview", Key: "sha256/preview"}
			pdfClaim := claimPDFTestFile(t, db, key)
			require.NoError(t, db.SaveProcurementAttachmentPDF(ctx, pdfClaim, preview))

			card.Title = "Revised procedure"
			require.NoError(t, db.EnqueueDueProcurementCards(ctx, id, time.Now().UTC()))
			saveCard()
			files, err := db.ReadTenderFiles(ctx, key, "", fileKey)
			require.NoError(t, err)
			require.Len(t, files, 1)
			require.Equal(t, "version", files[0].OriginalHash)
			require.NotNil(t, files[0].Original)
			require.NotNil(t, files[0].Preview)
			require.Equal(t, preview, *files[0].Preview)
			claims, err = db.ClaimProcurementWork(ctx, entities.ProcurementStageAttachment, 1, []string{id}, "")
			require.NoError(t, err)
			require.Len(t, claims, 1)
			require.Equal(t, "validator", claims[0].ETag)
			require.Equal(t, "yesterday", claims[0].LastModified)
			require.NoError(t, db.SaveProcurementAttachment(ctx, claims[0], entities.ProcurementAttachment{}))

			card.Files[0].URL += "/updated"
			require.NoError(t, db.EnqueueDueProcurementCards(ctx, id, time.Now().UTC()))
			saveCard()
			claims, err = db.ClaimProcurementWork(ctx, entities.ProcurementStageAttachment, 1, []string{id}, "")
			require.NoError(t, err)
			require.Len(t, claims, 1)
			require.Empty(t, claims[0].ETag)
			require.Empty(t, claims[0].LastModified)
			require.ErrorIs(t, db.SaveProcurementAttachment(ctx, claims[0], entities.ProcurementAttachment{}),
				storage.ErrAttachmentNotModifiedWithoutVersion)
		})
	}
}

func TestPartialProcurementCardPreservesKnownFilesAndCompleteVersion(t *testing.T) {
	db := procurementTestStore(t)
	ctx := t.Context()
	id := "partial-" + rand.Text()
	poll, err := db.BeginProcurementPoll(ctx, id, entities.ProcurementPollBootstrap)
	require.NoError(t, err)
	key := entities.ProcurementKey{Source: id, ExternalID: "card"}
	summary := entities.ProcurementSummary{
		Key:    key,
		Number: "card",
		Title:  "Поставка ПО",
		Status: entities.ProcurementStatusOpen,
	}
	require.NoError(t, db.SaveProcurementListPage(ctx, poll, entities.ProcurementListObservation{
		Records: []entities.ProcurementSummary{summary},
	}))

	save := func(card entities.ProcurementCard) entities.QualificationInput {
		t.Helper()
		claims, claimErr := db.ClaimProcurementWork(ctx, entities.ProcurementStageCard, 1, []string{id}, "")
		require.NoError(t, claimErr)
		require.Len(t, claims, 1)
		require.Equal(t, key, claims[0].Key)
		require.NoError(t, db.SaveProcurementCard(ctx, claims[0], card))
		in, _, readErr := db.ReadQualification(ctx, key, "test")
		require.NoError(t, readErr)
		require.NoError(t, db.EnqueueDueProcurementCards(ctx, id, time.Now().UTC()))
		return in
	}

	due := time.Now().UTC().Add(-time.Second)
	first := entities.ProcurementFile{ID: "first", Name: "first.docx", URL: "https://example.org/first"}
	second := entities.ProcurementFile{ID: "second", Name: "second.docx", URL: "https://example.org/second"}
	card := entities.ProcurementCard{
		ProcurementSummary: summary, Files: []entities.ProcurementFile{first}, Partial: true, RefreshAt: &due,
	}
	in := save(card)
	require.True(t, in.Card.Partial)
	require.NotEmpty(t, in.CardVersion)
	require.Len(t, in.Documents, 1)
	require.Equal(t, "pending", in.Documents[0].State)

	card.Files = []entities.ProcurementFile{second}
	in = save(card)
	require.True(t, in.Card.Partial)
	require.Len(t, in.Documents, 2)
	require.Equal(t, first, in.Documents[1].File)

	card.Partial, card.AttachmentsComplete = false, true
	in = save(card)
	require.False(t, in.Card.Partial)
	require.Len(t, in.Documents, 1)
	require.Equal(t, second, in.Documents[0].File)
	fullVersion := in.CardVersion

	card.Partial, card.AttachmentsComplete = true, false
	card.Files = nil
	in = save(card)
	require.False(t, in.Card.Partial)
	require.Equal(t, fullVersion, in.CardVersion)
	require.Len(t, in.Documents, 1)
	require.Equal(t, second, in.Documents[0].File)
}

func TestProcurementQueuePrefersEnabledSourcesWithoutReissuingLeases(t *testing.T) {
	db := procurementTestStore(t)
	ctx := t.Context()
	prefix := "queue-" + rand.Text()
	bidzaar, mosreg, sber, disabled := prefix+"-bidzaar", prefix+"-mosreg", prefix+"-sber", prefix+"-disabled"
	enabled := []string{bidzaar, mosreg, sber}

	for _, src := range []string{bidzaar, mosreg, sber, disabled} {
		t.Cleanup(func() { cleanupTenderReadData(t, db, src) })
		count := 4
		if src == bidzaar {
			count = 500
		}
		_, err := db.db.ExecContext(ctx, `
			INSERT INTO procurement (source, external_id, number, summary, status)
			SELECT $1, id::STRING, id::STRING, '{}', 'open' FROM generate_series(1, $2) AS g(id)
		`, src, count)
		require.NoError(t, err)
		_, err = db.db.ExecContext(ctx, `
			INSERT INTO procurement_file (source, external_id, file_key, file, active)
			SELECT source, external_id, 'file', '{}', true FROM procurement WHERE source = $1
		`, src)
		require.NoError(t, err)
		for _, stage := range []entities.ProcurementStage{
			entities.ProcurementStageCard, entities.ProcurementStageAttachment,
		} {
			_, err = db.db.ExecContext(ctx, `
				INSERT INTO procurement_work (source, external_id, stage, file_key, retry_at, lease_token, lease_until)
				SELECT source, external_id, $2, CASE WHEN $2 = 'card' THEN '' ELSE 'file' END,
					CASE WHEN external_id = '1' AND source = $4 THEN NULL
						WHEN source = $5 THEN now() - INTERVAL '3 hours'
						WHEN source = $3 THEN now() - INTERVAL '2 hours'
						ELSE now() - INTERVAL '1 hour' END,
					CASE WHEN external_id IN ('2', '3') AND source = $4 THEN 'previous' END,
					CASE WHEN external_id = '2' AND source = $4 THEN now() + INTERVAL '1 hour'
						WHEN external_id = '3' AND source = $4 THEN now() - INTERVAL '1 hour' END
				FROM procurement WHERE source = $1
			`, src, stage, bidzaar, mosreg, disabled)
			require.NoError(t, err)
		}
	}

	for _, tc := range []struct {
		stage   entities.ProcurementStage
		workers int
	}{
		{stage: entities.ProcurementStageCard, workers: 4},
		{stage: entities.ProcurementStageAttachment, workers: 3},
	} {
		stage, workers := tc.stage, tc.workers
		t.Run(string(stage), func(t *testing.T) {
			results := make(chan struct {
				preferred string
				claims    []entities.ProcurementClaim
				err       error
			}, workers)
			for i := range workers {
				preferred := enabled[i%len(enabled)]
				go func() {
					claims, err := db.ClaimProcurementWork(ctx, stage, 1, enabled, preferred)
					results <- struct {
						preferred string
						claims    []entities.ProcurementClaim
						err       error
					}{preferred: preferred, claims: claims, err: err}
				}()
			}

			seen := make(map[entities.ProcurementKey]bool)
			for range workers {
				result := <-results
				require.NoError(t, result.err)
				require.Len(t, result.claims, 1)
				claim := result.claims[0]
				require.Equal(t, result.preferred, claim.Key.Source)
				require.False(t, seen[claim.Key])
				seen[claim.Key] = true
				if result.preferred == mosreg {
					require.Equal(t, "3", claim.Key.ExternalID)
					require.NotEqual(t, "previous", claim.Token)
				}
			}

			claims, err := db.ClaimProcurementWork(ctx, stage, 1, enabled, mosreg)
			require.NoError(t, err)
			require.Len(t, claims, 1)
			require.Equal(t, entities.ProcurementKey{Source: mosreg, ExternalID: "4"}, claims[0].Key)
			claims, err = db.ClaimProcurementWork(ctx, stage, 1, enabled, mosreg)
			require.NoError(t, err)
			require.Len(t, claims, 1)
			require.Equal(t, bidzaar, claims[0].Key.Source)
		})
	}
}
