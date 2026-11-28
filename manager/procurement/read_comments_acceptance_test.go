package procurement

import (
	"encoding/base64"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/require"

	storecockroach "git.limits.run/ksg/ai_forge/backend/storage/cockroach"
)

func TestTenderCommentsSQLIsolateLotsAndUpdateCounts(t *testing.T) {
	db := tenderListSQLDatabase(t)
	seedTenderListSQLFixtures(t, db)
	reader := NewTenderReadManager(storecockroach.New(slog.Default(), db), tenderListSQLSettings())
	ctx := t.Context()
	now := tenderListSQLFixedNow()
	id := base64.RawURLEncoding.EncodeToString([]byte("tektorg\x1fmulti-tie\x1ftie-2"))
	sibling := base64.RawURLEncoding.EncodeToString([]byte("tektorg\x1fmulti-tie\x1ftie-10"))
	for _, text := range []string{"first comment", "second comment"} {
		_, found, err := reader.AddComment(ctx, now, id, text, "Менеджер")
		require.NoError(t, err)
		require.True(t, found)
	}
	feed, found, err := reader.ListComments(ctx, now, id)
	require.NoError(t, err)
	require.True(t, found)
	require.Len(t, feed, 2)
	require.Equal(t, "first comment", feed[0].Text)
	require.Equal(t, "second comment", feed[1].Text)
	require.NotEqual(t, feed[0].ID, feed[1].ID)
	otherFeed, found, err := reader.ListComments(ctx, now, sibling)
	require.NoError(t, err)
	require.True(t, found)
	require.Empty(t, otherFeed)

	detail, found, err := reader.Get(ctx, now, id)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, 2, detail.CommentsCount)
	require.Empty(t, detail.Comments)
	page, err := reader.List(ctx, now, TenderReadQuery{Page: 1, PageSize: 50})
	require.NoError(t, err)
	counts := make(map[string]int, len(page.Items))
	for _, row := range page.Items {
		counts[row.ID] = row.CommentsCount
	}
	require.Contains(t, counts, id)
	require.Contains(t, counts, sibling)
	require.Equal(t, 2, counts[id])
	require.Zero(t, counts[sibling])
}
