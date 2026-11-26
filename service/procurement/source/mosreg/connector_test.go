package mosreg

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/service/procurement/source"
)

func TestMosregActivePage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Xxx-Tenantid-Header") != "2" {
			http.Error(w, "missing tenant", http.StatusBadRequest)
			return
		}

		var body struct {
			Page    int             `json:"page"`
			State   string          `json:"tradeState"`
			Sorting json.RawMessage `json:"sortingParams"`
			From    string          `json:"filterDateFrom"`
		}
		if err := json.NewDecoder(r.Body).
			Decode(&body); err != nil || body.State != "15" ||
			string(body.Sorting) != "[]" || body.From != "2026-10-26T00:00:00.000Z" {

			http.Error(w, "invalid active query", http.StatusBadRequest)
			return
		}

		_, _ = fmt.Fprintf(w, `{"currpage":%d,"totalpages":2,"totalrecords":2,
			"invdata":[{"Id":%d,"TradeName":"Test order","TradeState":15,"IsSmp":true,
			"InitialPrice":0,"IsInitialPriceDefined":false,"LastModificationDate":"2026-11-26T09:18:00+03:00"}]}`,
			body.Page, 3804240+body.Page)
	}))
	t.Cleanup(server.Close)

	endpoint, err := url.Parse(server.URL)
	require.NoError(t, err)
	connector := New(server.Client(), endpoint)

	query := source.ListQuery{PublishedSince: time.Date(2026, 10, 26, 0, 0, 0, 0, time.UTC)}
	first, err := connector.List(t.Context(), query)
	require.NoError(t, err)
	require.False(t, first.End)
	require.Len(t, first.Observations, 1)
	require.Equal(t, "3804241", first.Observations[0].Key.ExternalID)
	require.NotNil(t, first.Observations[0].UpdatedAt)
	require.True(t, *first.Observations[0].SmallBusinessesOnly)
	require.Nil(t, first.Observations[0].InitialPrice)

	query.Cursor = first.NextCursor
	second, err := connector.List(t.Context(), query)
	require.NoError(t, err)
	require.True(t, second.End)
	require.Equal(t, "3804242", second.Observations[0].Key.ExternalID)
}
