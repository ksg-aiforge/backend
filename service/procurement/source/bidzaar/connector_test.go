package bidzaar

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
)

func TestBidzaarProcedureIdentity(t *testing.T) {
	const id = "01a2123d-88b1-70d8-8177-b0c11b426397"
	handler := http.NewServeMux()
	handler.HandleFunc("GET /api/process/light/procedures/available", func(w http.ResponseWriter, r *http.Request) {
		values := r.URL.Query()
		for key, want := range map[string]string{
			"paging.page": "1", "logic": "and", "sorting.key": "publishDate", "sorting.direction": "desc",
			"filters[0].field": "status", "filters[0].operator": "eq", "filters[0].value": "1",
			"filters[1].field": "publishDate", "filters[1].operator": "gte", "filters[1].value": "2026-10-26T00:00:00Z",
		} {
			if values.Get(key) != want {
				http.Error(w, "invalid parameter "+key, http.StatusBadRequest)
				return
			}
		}
		_, _ = w.Write([]byte(`{"items":[{"id":"` + id + `","number":"401-604","name":"Software","status":1}],
			"totalCount":1}`))
	})
	handler.HandleFunc("GET /app/process/light/"+id, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<a href="/app/files/download/0189e184-a551-7078-a74a-97d83bcfb7ac">Specification</a>
		<script type="application/json" id="bidzaar-state">{
			"one":{"b":{"id":"` + id + `","generalInformation":{"number":"401-604","name":"Software","files":[
				{"id":"attachment-1","fileId":"0189e184-a551-7078-a74a-97d83bcfb7ac","name":"Specification.pdf"},
				{"id":"attachment-2","fileId":"0189e184-a551-7078-a74a-97d83bcfb7ad","name":"Restricted.pdf"}
			]}}},
			"two":{"b":[{"id":"item","name":"Kaspersky","count":1.250,"unit":"pcs","files":[]}]}
		}</script>`))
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
	require.Equal(t, id, list.Observations[0].Key.ExternalID)
	require.Equal(t, "401-604", list.Observations[0].Number)

	card, err := connector.Card(t.Context(), source.CardQuery{Key: list.Observations[0].Key})
	require.NoError(t, err)
	require.Equal(t, "Kaspersky", card.Record.Lots[0].Items[0].Name)
	require.Equal(t, "1.250", *card.Record.Lots[0].Items[0].Quantity)
	require.Equal(t, []entities.ProcurementFile{
		{
			ID: "attachment-1", Name: "Specification.pdf",
			URL: server.URL + "/app/files/download/0189e184-a551-7078-a74a-97d83bcfb7ac",
		},
		{ID: "attachment-2", Name: "Restricted.pdf"},
	}, card.Record.Files)
}

func TestBidzaarClosedForSubmissions(t *testing.T) {
	const id = "01981dea-849b-788a-9f56-40638a32682f"
	now := time.Now().UTC()
	past := now.Add(-24 * time.Hour).Format(time.RFC3339)
	future := now.Add(24 * time.Hour).Format(time.RFC3339)
	tests := []struct {
		name     string
		status   int
		deadline string
		want     entities.ProcurementStatus
	}{
		{"review", 2, past, entities.ProcurementStatusClosed},
		{"code_3_expired", 3, past, entities.ProcurementStatusClosed},
		{"code_3_future", 3, future, entities.ProcurementStatusUnknown},
		{"code_3_missing_deadline", 3, "", entities.ProcurementStatusUnknown},
		{"code_3_invalid_deadline", 3, "invalid", entities.ProcurementStatusUnknown},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			handler := http.NewServeMux()
			handler.HandleFunc(
				"GET /api/process/light/procedures/available",
				func(w http.ResponseWriter, _ *http.Request) {
					_, _ = fmt.Fprintf(w, `{"items":[{"id":%q,"number":"232-092","status":%d,
					"acceptanceEndDate":%q}],"totalCount":1}`, id, tt.status, tt.deadline)
				},
			)
			handler.HandleFunc("GET /app/process/light/"+id, func(w http.ResponseWriter, _ *http.Request) {
				_, _ = fmt.Fprintf(w, `<script type="application/json" id="bidzaar-state">{
					"one":{"b":{"id":%q,"generalInformation":{"number":"232-092","status":%d},
						"parameters":{"acceptanceEndDate":%q}}}
				}</script>`, id, tt.status, tt.deadline)
			})
			server := httptest.NewServer(handler)
			t.Cleanup(server.Close)
			endpoint, err := url.Parse(server.URL)
			require.NoError(t, err)
			connector := New(server.Client(), endpoint)

			list, err := connector.List(t.Context(), source.ListQuery{})
			require.NoError(t, err)
			require.Len(t, list.Observations, 1)
			require.Equal(t, tt.want, list.Observations[0].Status)
			require.Equal(t, strconv.Itoa(tt.status), list.Observations[0].OriginalStatus)

			card, err := connector.Card(t.Context(), source.CardQuery{Key: list.Observations[0].Key})
			require.NoError(t, err)
			require.Equal(t, tt.want, card.Record.Status)
			require.Equal(t, strconv.Itoa(tt.status), card.Record.OriginalStatus)
		})
	}
}
