package fabrikant

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source"
)

func TestFabrikantPublicationRange(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		values := r.URL.Query()
		if r.URL.Path != "/44/catalog/procedure" ||
			values.Get("publication_datetime-from") != "25.11.2026" ||
			values.Get("publication_datetime-to") != "26.11.2026" ||
			len(values["lot_status_id[]"]) != 2 || values["lot_status_id[]"][0] != "25" ||
			values["lot_status_id[]"][1] != "103" || values.Get("order") != "publication_datetime" ||
			values.Get("dir") != "desc" {

			http.Error(w, "wrong calendar bounds", http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`<div class="mte-grid"><table><tr>
			<td class="row-publication_datetime">25.11.2026 12:30:00<span class="tz"><br/>(MSK+00:00)</span></td>
			<td><a href="/44/procedure/zmo/0839500000226900127?backurl=ignored">Test procurement</a></td>
			<td class="row-status">Прием заявок</td>
		</tr></table><ul class="pagination pull-left"><li class="active"><span>1</span></li>
			<li class="disabled"><span>→</span></li></ul></div>`))
	}))
	t.Cleanup(server.Close)
	endpoint, err := url.Parse(server.URL)
	require.NoError(t, err)
	connector := New(server.Client(), endpoint)

	page, err := connector.List(t.Context(), source.ListQuery{
		Mode: entities.ProcurementPollIncremental,
		From: time.Date(2026, 11, 25, 18, 0, 0, 0, time.UTC),
		To:   time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC),
	})
	require.NoError(t, err)
	require.True(t, page.End)
	require.Len(t, page.Observations, 1)
	require.Equal(t, "0839500000226900127", page.Observations[0].Number)
	require.Equal(t, server.URL+"/44/procedure/zmo/0839500000226900127", page.Observations[0].URL)
	require.Equal(t, entities.ProcurementStatusOpen, page.Observations[0].Status)
	require.Equal(t, "Прием заявок", page.Observations[0].OriginalStatus)
	require.NotNil(t, page.Observations[0].PublishedAt)
	require.Equal(t, time.Date(2026, 11, 25, 9, 30, 0, 0, time.UTC), *page.Observations[0].PublishedAt)
}

func TestPublishedCardUsesCurrentStage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<h1>Test procurement</h1><div><h2>Этапы процедуры</h2>
			<span data-slot="badge" role="badge">Прием предложений</span></div>`))
	}))
	t.Cleanup(server.Close)
	endpoint, err := url.Parse(server.URL)
	require.NoError(t, err)

	card, err := New(server.Client(), endpoint).Card(t.Context(), source.CardQuery{
		Key: entities.ProcurementKey{Source: ID, ExternalID: "0839500000226900127"},
		URL: server.URL + "/44/procedure/zmo/0839500000226900127",
	})
	require.NoError(t, err)
	require.Equal(t, entities.ProcurementStatusOpen, card.Record.Status)
	require.Equal(t, "Прием предложений", card.Record.OriginalStatus)
}

func TestExplicitEmptyCatalogCompletesPoll(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<table class="mte-grid-table"><tr>
			<td class="mte-grid-notfound">Данных не найдено</td></tr></table>
			<div class="mte-grid-paginator"><ul class="pagination"></ul></div>`))
	}))
	t.Cleanup(server.Close)
	endpoint, err := url.Parse(server.URL)
	require.NoError(t, err)

	page, err := New(server.Client(), endpoint).List(t.Context(), source.ListQuery{})
	require.NoError(t, err)
	require.True(t, page.End)
	require.Empty(t, page.Observations)
}

func TestTruncatedListCannotCompletePoll(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(
			[]byte(
				`<div class="mte-grid"><table><tr><td><a href="/44/procedure/zmo/123">Test</a></td></tr></table></div>`,
			),
		)
	}))
	t.Cleanup(server.Close)
	endpoint, err := url.Parse(server.URL)
	require.NoError(t, err)
	result, err := New(server.Client(), endpoint).List(t.Context(), source.ListQuery{})
	require.Error(t, err)
	require.False(t, result.End)
}
