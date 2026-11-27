package procurement

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source/b2bcenter"
)

func TestB2BCenterReturnsToNewestAfterAFailedSearch(t *testing.T) {
	for _, failedQuery := range []int{2, 19} {
		t.Run(strconv.Itoa(failedQuery), func(t *testing.T) {
			now := time.Now()
			published := now.In(time.FixedZone("MSK", 3*60*60)).Format("02.01.2006 15:04")
			var requests atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				request := int(requests.Add(1))
				if request == failedQuery {
					w.Header().Set("Retry-After", "2")
					w.WriteHeader(http.StatusTooManyRequests)
					return
				}
				if r.URL.Query().Has("query") {
					_, _ = w.Write([]byte(`{"trades":[]}`))
					return
				}
				id := 471
				if request > failedQuery {
					id = 472
				}
				_, _ = fmt.Fprintf(w, `{"trades":[{"trade_id":%d,"url":"/market/it/tender-%d/",
					"description":"Лицензии","date_published":%q}]}`, id, id, published)
			}))
			t.Cleanup(server.Close)
			endpoint, err := url.Parse(server.URL)
			require.NoError(t, err)
			connector := b2bcenter.New(server.Client(), endpoint)
			store := &pollStore{started: entities.ProcurementPoll{
				Source: b2bcenter.ID, Mode: entities.ProcurementPollBootstrap, StartedAt: now,
			}}
			manager := New(store, &attachmentStorage{}, map[string]Settings{b2bcenter.ID: {Connector: connector}})

			_, err = manager.Poll(t.Context(), b2bcenter.ID, entities.ProcurementPollIncremental)
			var rateLimit *source.HTTPError
			require.ErrorAs(t, err, &rateLimit)
			require.Equal(t, 2*time.Second, rateLimit.RetryAfter)
			require.False(t, store.outcome.Complete)
			require.Equal(t, "http_429", store.outcome.ErrorCode)

			store.started.Cursor = strconv.Itoa(failedQuery)
			_, err = manager.Poll(t.Context(), b2bcenter.ID, entities.ProcurementPollIncremental)
			require.NoError(t, err)
			require.True(t, store.outcome.Complete)
			require.Empty(t, store.outcome.ErrorCode)
			require.Len(t, store.records, 2)
			require.Equal(t, "472", store.records[1].Key.ExternalID)
		})
	}
}
