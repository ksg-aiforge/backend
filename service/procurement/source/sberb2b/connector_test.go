package sberb2b

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/service/procurement/source"
)

func TestSberMissingPrice(t *testing.T) {
	handler := http.NewServeMux()
	handler.HandleFunc("POST /request/get-public-requests", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			OrderBy  map[string]string            `json:"orderBy"`
			SelectBy map[string]map[string]string `json:"selectBy"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil ||
			r.URL.Query().Get("r_published_at") != "desc" || body.OrderBy["r_published_at"] != "desc" ||
			body.SelectBy["where"]["r_public_request_status"] != "receiving_kp" ||
			body.SelectBy["where"]["published_at"] != "2026-10-26T03:00:00+03:00" {

			http.Error(w, "invalid publication and status filters", http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`{"success":true,"data":{"list":[{"number":56351262,
			"name":"Test license","public_request_status":"receiving_kp","without_start_price":true}],"total":1}}`))
	})
	handler.HandleFunc("GET /needs/56351262", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<need-for-public-page :need="{&quot;number&quot;:56351262,
			&quot;name&quot;:&quot;Test license&quot;,&quot;without_start_price&quot;:true,
			&quot;need_condition&quot;:{&quot;total_price&quot;:0}}"></need-for-public-page>`))
	})
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	endpoint, err := url.Parse(server.URL)
	require.NoError(t, err)

	connector := New(server.Client(), endpoint)
	list, err := connector.List(t.Context(), source.ListQuery{
		PublishedSince: time.Date(2026, 10, 26, 0, 0, 0, 0, time.UTC),
	})
	require.NoError(t, err)
	require.Len(t, list.Observations, 1)
	require.Equal(t, "56351262", list.Observations[0].Number)

	card, err := connector.Card(t.Context(), source.CardQuery{Key: list.Observations[0].Key})
	require.NoError(t, err)
	require.Equal(t, "Test license", card.Record.Title)
	require.Nil(t, card.Record.Price)
}
