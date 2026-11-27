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

func TestAwaitingOpenSuspendsWorkAndFencesLeasesAcrossReopen(t *testing.T) {
	db := procurementTestStore(t)
	ctx := t.Context()
	key := entities.ProcurementKey{Source: "awaiting-" + rand.Text(), ExternalID: "one"}
	t.Cleanup(func() {
		cleanup := context.Background()
		require.NoError(t, db.PruneMatches(cleanup, key, nil))
		for _, table := range []string{
			"procurement_qualification", "procurement_work", "procurement_file_version",
			"procurement_file", "procurement_card_version", "procurement",
		} {
			_, err := db.db.ExecContext(cleanup, "DELETE FROM "+table+" WHERE source=$1", key.Source)
			require.NoError(t, err)
		}
	})

	deadline := time.Now().Add(time.Hour)
	card := entities.ProcurementCard{
		ProcurementSummary: entities.ProcurementSummary{
			Key: key, Number: "one", Status: entities.ProcurementStatusOpen, Deadline: &deadline,
		},
		AttachmentsComplete: true,
		Files: []entities.ProcurementFile{{
			ID: "spec", Name: "spec.pdf", URL: "https://example.test/spec.pdf",
		}},
	}
	require.NoError(t, db.saveSummary(ctx, card.ProcurementSummary, time.Time{}))
	saveCard := func(current entities.ProcurementCard) {
		t.Helper()
		require.NoError(t, db.enqueueWork(ctx, key, entities.ProcurementStageCard, "", true))
		claims, err := db.ClaimProcurementWork(ctx, entities.ProcurementStageCard, 1, []string{key.Source}, key.Source)
		require.NoError(t, err)
		require.Len(t, claims, 1)
		require.NoError(t, db.SaveProcurementCard(ctx, claims[0], current))
	}
	claimFile := func() []entities.ProcurementClaim {
		t.Helper()
		claims, err := db.ClaimProcurementWork(
			ctx, entities.ProcurementStageAttachment, 1, []string{key.Source}, key.Source,
		)
		require.NoError(t, err)
		return claims
	}
	saveCard(card)
	attachments := claimFile()
	require.Len(t, attachments, 1)
	oldAttachment := attachments[0]
	file := entities.ProcurementAttachment{Object: &entities.ProcurementObject{
		Key: "objects/spec", SHA256: "spec", MediaType: "application/pdf", Size: 1024,
	}}
	require.NoError(t, db.SaveProcurementAttachment(ctx, oldAttachment, file))
	input, err := db.qualificationInput(ctx, key, key.Source)
	require.NoError(t, err)
	require.NoError(t, db.scheduleQualificationInput(ctx, input))
	oldQualification, err := db.ClaimQualification(ctx, key.Source)
	require.NoError(t, err)
	require.NotNil(t, oldQualification)

	require.NoError(t, db.enqueueWork(ctx, key, entities.ProcurementStageAttachment, oldAttachment.FileKey, true))
	attachments = claimFile()
	require.Len(t, attachments, 1)
	oldAttachment = attachments[0]
	match := entities.MatchKey{ProcurementKey: key, Scope: key.Source, Version: "v1"}
	require.NoError(t, db.ScheduleMatch(ctx, match))
	oldMatch, err := db.ClaimMatch(ctx, key.Source, time.Hour)
	require.NoError(t, err)
	require.NotNil(t, oldMatch)

	waiting := card
	waiting.Status = entities.ProcurementStatusAwaitingOpen
	waiting.RefreshAt = &deadline
	saveCard(waiting)
	require.NoError(t, db.PruneMatches(ctx, key, nil))
	matchRows, err := db.MatchRows(ctx, match)
	require.NoError(t, err)
	require.Len(t, matchRows, 1)
	require.Empty(t, claimFile())
	qualification, err := db.ClaimQualification(ctx, key.Source)
	require.NoError(t, err)
	require.Nil(t, qualification)
	matching, err := db.ClaimMatch(ctx, key.Source, time.Hour)
	require.NoError(t, err)
	require.Nil(t, matching)
	_, found, err := db.ReadTenderProcedure(ctx, key, entities.ProcurementFixtureSettings{}, time.Now())
	require.NoError(t, err)
	require.False(t, found)
	require.ErrorIs(
		t, db.FailProcurementWork(ctx, oldAttachment, entities.ProcurementWorkFailure{}), storage.ErrStaleLease,
	)

	saveCard(card)
	require.ErrorIs(t, db.SaveProcurementAttachment(ctx, oldAttachment, file), storage.ErrStaleLease)
	require.ErrorIs(t, db.SaveQualification(ctx, *oldQualification, nil, nil), storage.ErrStaleQualification)
	require.ErrorIs(t, db.CompleteMatch(ctx, *oldMatch, []byte("{}"), nil), storage.ErrStaleLease)

	attachments = claimFile()
	require.Len(t, attachments, 1)
	require.NotEqual(t, oldAttachment.Token, attachments[0].Token)
	require.NoError(t, db.SaveProcurementAttachment(ctx, attachments[0], file))
	qualification, err = db.ClaimQualification(ctx, key.Source)
	require.NoError(t, err)
	require.NotNil(t, qualification)
	require.NoError(t, db.SaveQualification(ctx, *qualification, nil, nil))
	matching, err = db.ClaimMatch(ctx, key.Source, time.Hour)
	require.NoError(t, err)
	require.NotNil(t, matching)
	require.NoError(t, db.CompleteMatch(ctx, *matching, []byte("{}"), nil))
}

func TestAwaitingOpenBackfillUsesConfirmedCardDeadline(t *testing.T) {
	db := procurementTestStore(t)
	source := "awaiting-migration-" + rand.Text()
	up, err := EmbedFS.ReadFile("migrations/000012_awaiting_open.up.sql")
	require.NoError(t, err)
	down, err := EmbedFS.ReadFile("migrations/000012_awaiting_open.down.sql")
	require.NoError(t, err)
	t.Cleanup(func() {
		ctx := context.Background()
		for _, table := range []string{"procurement_work", "procurement_card_version", "procurement"} {
			_, cleanupErr := db.db.ExecContext(ctx, "DELETE FROM "+table+" WHERE source=$1", source)
			require.NoError(t, cleanupErr)
		}
	})

	ctx := t.Context()
	_, err = db.db.ExecContext(ctx, `
		INSERT INTO procurement (source, external_id, number, summary, status, card_hash)
		VALUES ($1,'future','1',jsonb_build_object('deadline',now()-INTERVAL '1 day'),'unknown','existing'),
		       ($1,'past','2',jsonb_build_object('deadline',now()-INTERVAL '1 day'),'unknown',NULL),
		       ($1,'open','3',jsonb_build_object('deadline',now()+INTERVAL '1 day'),'open',NULL),
		       ($1,'closed','4',jsonb_build_object('deadline',now()+INTERVAL '1 day'),'closed',NULL)
	`, source)
	require.NoError(t, err)
	_, err = db.db.ExecContext(ctx, `
		INSERT INTO procurement_card_version (source,external_id,hash,card)
		VALUES ($1,'future','existing',jsonb_build_object('deadline',now()+INTERVAL '1 day','status','unknown'))
	`, source)
	require.NoError(t, err)
	_, err = db.db.ExecContext(ctx, `
		INSERT INTO procurement_work (source,external_id,stage,last_error)
		VALUES ($1,'future','card','size_limit')
	`, source)
	require.NoError(t, err)
	read := func(id string) (string, bool) {
		t.Helper()
		var row struct {
			Status string `db:"status"`
			Due    bool   `db:"due"`
		}
		require.NoError(t, db.db.GetContext(ctx, &row, `
			SELECT status, next_refresh IS NOT NULL AS due FROM procurement WHERE source=$1 AND external_id=$2
		`, source, id))
		return row.Status, row.Due
	}
	_, err = db.db.ExecContext(ctx, string(up))
	require.NoError(t, err)
	wait, due := read("future")
	require.Equal(t, "awaiting_open", wait)
	require.True(t, due)
	require.NoError(t, db.EnqueueDueProcurementCards(ctx, source, time.Now().Add(time.Minute)))
	claims, err := db.ClaimProcurementWork(ctx, entities.ProcurementStageCard, 1, []string{source}, source)
	require.NoError(t, err)
	require.Len(t, claims, 1)
	require.Equal(t, "future", claims[0].Key.ExternalID)
	require.Equal(t, entities.ProcurementStatusAwaitingOpen, claims[0].CurrentStatus)
	for id, expected := range map[string]string{"past": "unknown", "open": "open", "closed": "closed"} {
		status, hasRefresh := read(id)
		require.Equal(t, expected, status)
		require.False(t, hasRefresh)
	}
	var saved string
	require.NoError(t, db.db.GetContext(ctx, &saved,
		"SELECT card->>'status' FROM procurement_card_version WHERE source=$1 AND hash='existing'", source))
	require.Equal(t, "unknown", saved)

	_, err = db.db.ExecContext(ctx, string(down))
	require.NoError(t, err)
	status, _ := read("future")
	require.Equal(t, "unknown", status)
}
