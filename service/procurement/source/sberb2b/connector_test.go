package sberb2b

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/service/procurement/source"
)

func TestSberMissingPrice(t *testing.T) {
	handler := http.NewServeMux()
	handler.HandleFunc("POST /request/get-public-requests", func(w http.ResponseWriter, _ *http.Request) {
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
	list, err := connector.List(t.Context(), source.ListQuery{})
	require.NoError(t, err)
	require.Len(t, list.Observations, 1)
	require.Equal(t, "56351262", list.Observations[0].Number)

	card, err := connector.Card(t.Context(), source.CardQuery{Key: list.Observations[0].Key})
	require.NoError(t, err)
	require.Equal(t, "Test license", card.Record.Title)
	require.Nil(t, card.Record.Price)
}
