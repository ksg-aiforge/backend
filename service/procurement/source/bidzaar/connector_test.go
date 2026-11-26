package bidzaar

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source"
)

func TestBidzaarProcedureIdentity(t *testing.T) {
	const id = "01a2123d-88b1-70d8-8177-b0c11b426397"
	handler := http.NewServeMux()
	handler.HandleFunc("GET /api/process/light/procedures/available", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"items":[{"id":"` + id + `","number":"401-604","name":"Software","status":1}],
			"totalCount":1}`))
	})
	handler.HandleFunc("GET /app/process/light/"+id, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<script type="application/json" id="bidzaar-state">{
			"one":{"b":{"id":"` + id + `","generalInformation":{"number":"401-604","name":"Software"}}},
			"two":{"b":[{"id":"item","name":"Kaspersky","count":1.250,"unit":"pcs","files":[]}]}
		}</script>`))
	})
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	endpoint, err := url.Parse(server.URL)
	require.NoError(t, err)

	connector := New(server.Client(), endpoint)
	list, err := connector.List(t.Context(), source.ListQuery{})
	require.NoError(t, err)
	require.Len(t, list.Observations, 1)
	require.Equal(t, id, list.Observations[0].Key.ExternalID)
	require.Equal(t, "401-604", list.Observations[0].Number)

	card, err := connector.Card(t.Context(), source.CardQuery{Key: list.Observations[0].Key})
	require.NoError(t, err)
	require.Equal(t, "Kaspersky", card.Record.Lots[0].Items[0].Name)
	require.Equal(t, "1.250", *card.Record.Lots[0].Items[0].Quantity)
}

func TestBidzaarClosedForSubmissions(t *testing.T) {
	const id = "01981dea-849b-788a-9f56-40638a32682f"
	handler := http.NewServeMux()
	handler.HandleFunc("GET /api/process/light/procedures/available", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"items":[{"id":"` + id + `","number":"232-092","status":2,
			"acceptanceEndDate":"2026-09-25T09:00:00Z"}],"totalCount":1}`))
	})
	handler.HandleFunc("GET /app/process/light/"+id, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<script type="application/json" id="bidzaar-state">{
			"one":{"b":{"id":"` + id + `","generalInformation":{"number":"232-092","status":2},
				"parameters":{"acceptanceEndDate":"2026-09-25T09:00:00Z"}}}
		}</script>`))
	})
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	endpoint, parseErr := url.Parse(server.URL)
	require.NoError(t, parseErr)
	connector := New(server.Client(), endpoint)

	t.Run("list", func(t *testing.T) {
		list, err := connector.List(t.Context(), source.ListQuery{})
		require.NoError(t, err)
		require.Len(t, list.Observations, 1)
		require.Equal(t, entities.ProcurementStatusClosed, list.Observations[0].Status)
		require.Equal(t, "2", list.Observations[0].OriginalStatus)
	})
	t.Run("card", func(t *testing.T) {
		key := entities.ProcurementKey{Source: ID, ExternalID: id}
		card, err := connector.Card(t.Context(), source.CardQuery{Key: key})
		require.NoError(t, err)
		require.Equal(t, entities.ProcurementStatusClosed, card.Record.Status)
		require.Equal(t, "2", card.Record.OriginalStatus)
	})
}
