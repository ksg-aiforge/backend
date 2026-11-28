package cockroach

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source/b2bcenter"
)

func TestB2BCenterDuplicateSearchKeepsTheOriginalCardLease(t *testing.T) {
	store := procurementTestStore(t)
	ctx := t.Context()
	id := strconv.FormatInt(time.Now().UnixNano(), 10)
	sourceID := b2bcenter.ID
	poll, err := store.BeginProcurementPoll(ctx, sourceID, entities.ProcurementPollBootstrap)
	require.NoError(t, err)
	published := time.Now().In(time.FixedZone("MSK", 3*60*60)).Format("02.01.2006 15:04")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		description := "Лицензии\nДоставка включена"
		if r.URL.Query().Has("query") {
			description = "<mark>Лицензии</mark> Доставка включена"
		}
		_, _ = fmt.Fprintf(w, `{"trades":[{"trade_id":%s,"url":"/market/it/tender-%s/",
			"description":%q,"date_published":%q}]}`, id, id, description, published)
	}))
	t.Cleanup(server.Close)
	endpoint, err := url.Parse(server.URL)
	require.NoError(t, err)
	connector := b2bcenter.New(server.Client(), endpoint)
	first, err := connector.List(ctx, source.ListQuery{})
	require.NoError(t, err)
	require.Len(t, first.Observations, 1)
	require.NoError(t, store.SaveProcurementListPage(ctx, poll, entities.ProcurementListObservation{
		Records: first.Observations, NextCursor: first.NextCursor,
	}))
	claims, err := store.ClaimProcurementWork(ctx, entities.ProcurementStageCard, 1, []string{sourceID}, sourceID)
	require.NoError(t, err)
	require.Len(t, claims, 1)
	require.Equal(t, id, claims[0].Key.ExternalID)

	second, err := connector.List(ctx, source.ListQuery{Cursor: first.NextCursor})
	require.NoError(t, err)
	require.NoError(t, store.SaveProcurementListPage(ctx, poll, entities.ProcurementListObservation{
		Records: second.Observations, NextCursor: second.NextCursor,
	}))
	card := entities.ProcurementCard{ProcurementSummary: second.Observations[0]}
	card.Title = "Лицензии"
	require.NoError(t, store.SaveProcurementCard(ctx, claims[0], card))
	require.NoError(t, store.FinishProcurementPoll(ctx, poll, entities.ProcurementPollResult{Complete: true}))
	duplicates, err := store.ClaimProcurementWork(ctx, entities.ProcurementStageCard, 1, []string{sourceID}, sourceID)
	require.NoError(t, err)
	require.Empty(t, duplicates)
}
