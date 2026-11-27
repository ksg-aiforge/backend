package fabrikant

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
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

func TestSummaryTakesRegistryRowFields(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<div class="mte-grid"><table><tr id="rowId-2162497" class="odd">
			<td class="row-type "><span class="label label-primary label-small">ЭА</span></td>
			<td class="row-procedure_number">0332300108626000005</td>
			<td class="row-procedure_name"><a href="/44/procedure/ea21/0332300108626000005?&backurl=abc">Поставка сгущенного молока</a></td>
			<td class="row-contract_start_price sortable">58 410.18 RUB</td>
			<td class="row-placer_name"><a href="/organization/view/674579">ГКОУ &quot;ШКОЛА № 10&quot;</a> </td>
			<td class="row-customer_name "><a href="/organization/view/674579">ГКОУ &quot;ШКОЛА № 10&quot;</a> </td>
			<td class="row-publication_datetime">26.11.2026 23:19:57<span class="tz"><br/>(MSK+00:00)</span></td>
			<td class="row-request_end_give_datetime">04.12.2026 09:00:00<span class="tz"><br/>(MSK+00:00)</span></td>
			<td class="row-status ">Прием заявок</td>
		</tr><tr>
			<td class="row-procedure_name"><a href="/44/procedure/ea21/0332300108626000006">Без цены</a></td>
			<td class="row-contract_start_price"></td>
			<td class="row-request_end_give_datetime">не указано</td>
		</tr></table><ul class="pagination"><li class="active"><span>1</span></li>
			<li class="disabled"><span>→</span></li></ul></div>`))
	}))
	t.Cleanup(server.Close)
	endpoint, err := url.Parse(server.URL)
	require.NoError(t, err)

	page, err := New(server.Client(), endpoint).List(t.Context(), source.ListQuery{})
	require.NoError(t, err)
	require.Len(t, page.Observations, 2)

	first := page.Observations[0]
	require.NotNil(t, first.InitialPrice)
	require.Equal(t, "58410.18", *first.InitialPrice)
	require.Equal(t, `ГКОУ "ШКОЛА № 10"`, first.CustomerName)
	require.NotNil(t, first.Deadline)
	require.Equal(t, time.Date(2026, 12, 4, 6, 0, 0, 0, time.UTC), *first.Deadline)

	second := page.Observations[1]
	require.Nil(t, second.InitialPrice)
	require.Nil(t, second.Deadline)
	require.Empty(t, second.CustomerName)
}

func serveCard(t *testing.T, page string) source.Card {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/documentation") {
			_, _ = w.Write([]byte(`<html></html>`))
			return
		}
		_, _ = w.Write([]byte(page))
	}))
	t.Cleanup(server.Close)
	endpoint, err := url.Parse(server.URL)
	require.NoError(t, err)

	card, err := New(server.Client(), endpoint).Card(t.Context(), source.CardQuery{
		Key: entities.ProcurementKey{Source: ID, ExternalID: "0306300054126000093"},
		URL: server.URL + "/44/procedure/ea21/0306300054126000093",
	})
	require.NoError(t, err)

	return card
}

func TestCardReadsFieldPairsAndIKZClass(t *testing.T) {
	fixture, err := os.ReadFile("testdata/card.html")
	require.NoError(t, err)

	record := serveCard(t, string(fixture)).Record
	require.Equal(
		t, "Оказание услуг по предоставлению сертификатов технической поддержки программного комплекса ViPNet",
		record.Title,
	)
	require.NotNil(t, record.Price)
	require.Equal(t, "402983.33", *record.Price)
	require.NotNil(t, record.InitialPrice)
	require.Equal(t, "402983.33", *record.InitialPrice)
	require.NotNil(t, record.Deadline)
	require.Equal(t, time.Date(2026, 12, 7, 6, 0, 0, 0, time.UTC), *record.Deadline)
	require.Equal(t, "Электронный аукцион", record.Kind)
	require.Equal(t, "1001105551", record.Organizer.INN)
	require.Contains(t, record.Organizer.Name, "ДЕТСКАЯ ПОЛИКЛИНИКА")
	require.Equal(t, "Российский рубль", record.Properties["Валюта"])
	require.Equal(t, "262100110555110010100100980936202244", record.Properties["ikz"])
	require.Equal(t, "62.02", record.Properties["okpd2Class"])
	require.NotContains(t, record.Properties, "Ответственный сотрудник")
}

func TestCardIKZWithSeveralClassesGivesNoSignal(t *testing.T) {
	fixture, err := os.ReadFile("testdata/card.html")
	require.NoError(t, err)
	page := strings.ReplaceAll(
		string(fixture), "262100110555110010100100980936202244", "262100110555110010100100980930000244",
	)

	record := serveCard(t, page).Record
	require.Equal(t, "262100110555110010100100980930000244", record.Properties["ikz"])
	require.NotContains(t, record.Properties, "okpd2Class")
}

func TestCardKeepsTimeTagDeadlineWithoutFields(t *testing.T) {
	record := serveCard(t, `<h1>Test</h1><time datetime="2026-12-01 10:00:00">x</time>`).Record
	require.Equal(t, "Test", record.Title)
	require.NotNil(t, record.Deadline)
	require.Empty(t, record.Properties)
}
