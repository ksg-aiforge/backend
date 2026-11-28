package fabrikant

import (
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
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
	require.Equal(t, map[string]string{
		"ikz": "262100110555110010100100980936202244", "okpd2Class": "62.02",
		"method": "Электронный аукцион", "currency": "Российский рубль",
	}, record.Properties)
}

func TestCardDropsFreeFormPairsFromProperties(t *testing.T) {
	fixture, err := os.ReadFile("testdata/card.html")
	require.NoError(t, err)
	extra := `<div data-slot="field-root"><label data-slot="field-label">Телефон</label>` +
		`<div data-slot="field-text">8-000-000-00-00</div></div>` +
		`<div data-slot="field-root"><label data-slot="field-label">E-mail</label>` +
		`<div data-slot="field-text">person@example.com</div></div>`
	page := strings.Replace(string(fixture), "</body>", extra+"</body>", 1)
	require.NotEqual(t, string(fixture), page)

	record := serveCard(t, page).Record
	for key, value := range record.Properties {
		require.NotContains(t, []string{"Телефон", "E-mail", "Ответственный сотрудник"}, key)
		require.NotContains(t, value, "person@example.com")
		require.NotContains(t, value, "8-000")
	}
	require.Len(t, record.Properties, 4)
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

// fakeRegistry serves registry pages. totals maps a window ("from..to") to its row count; a window is a
// single day for day slicing or the whole poll range.
type fakeRegistry struct {
	totals   map[string]int
	requests []string
}

func (f *fakeRegistry) handler(t *testing.T) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		values := r.URL.Query()
		window := values.Get("publication_datetime-from") + ".." + values.Get("publication_datetime-to")
		page, _ := strconv.Atoi(values.Get("page"))
		dir := values.Get("dir")
		f.requests = append(f.requests, fmt.Sprintf("%s %s %d", window, dir, page))

		total := f.totals[window]
		rows := min(max(total-(page-1)*10, 0), 10)
		if page > 100 {
			rows = 0
		}
		var body strings.Builder
		fmt.Fprintf(&body, `<div class="mte-grid"><table>`)
		if total == 0 {
			body.WriteString(`<tr><td class="mte-grid-notfound">Данных не найдено</td></tr>`)
		}
		for i := range rows {
			rank := (page-1)*10 + i
			if dir == "asc" {
				rank = total - 1 - rank
			}
			published := time.Date(2026, 11, 27, 23, 0, 0, 0, time.UTC).Add(-time.Duration(rank) * time.Second)
			fmt.Fprintf(&body,
				`<tr><td class="row-publication_datetime">%s<span class="tz"><br/>(MSK+00:00)</span></td>`+
					`<td><a href="/44/procedure/zmo/%s-%d">Row</a></td></tr>`,
				published.Format("02.01.2006 15:04:05"), strings.ReplaceAll(window, "..", "-"), rank)
		}
		fmt.Fprintf(&body, `</table><span class="input-group-addon">Всего: %d</span>`, total)
		if total > 0 {
			fmt.Fprintf(&body,
				`<div class="mte-grid-paginator"><ul class="pagination"><li class="active"><span>%d</span></li>`, page)
			if page >= min((total+9)/10, 100) {
				body.WriteString(`<li class="disabled"><span>→</span></li>`)
			} else {
				fmt.Fprintf(&body, `<li><a href="?page=%d">→</a></li>`, page+1)
			}
			body.WriteString(`</ul></div>`)
		}
		body.WriteString(`</div>`)
		_, _ = w.Write([]byte(body.String()))
	}
}

func readAll(t *testing.T, connector *Connector, query source.ListQuery) int {
	t.Helper()
	pages := 0
	for range 400 {
		page, err := connector.List(t.Context(), query)
		require.NoError(t, err)
		pages++
		if page.End {
			return pages
		}
		require.NotEmpty(t, page.NextCursor)
		require.NotEqual(t, query.Cursor, page.NextCursor)
		query.Cursor = page.NextCursor
	}
	require.Fail(t, "cursor never ended")

	return pages
}

func newRegistry(t *testing.T, totals map[string]int) (*Connector, *fakeRegistry) {
	t.Helper()
	registry := &fakeRegistry{totals: totals}
	server := httptest.NewServer(registry.handler(t))
	t.Cleanup(server.Close)
	endpoint, err := url.Parse(server.URL)
	require.NoError(t, err)

	return New(server.Client(), endpoint), registry
}

func TestWindowAboveRegistryLimitIsReadByDays(t *testing.T) {
	connector, registry := newRegistry(t, map[string]int{
		"25.11.2026..27.11.2026": 1300,
		"27.11.2026..27.11.2026": 1170,
		"26.11.2026..26.11.2026": 5,
		"25.11.2026..25.11.2026": 0,
	})
	readAll(t, connector, source.ListQuery{
		Mode:           entities.ProcurementPollBootstrap,
		PublishedSince: time.Date(2026, 11, 25, 5, 0, 0, 0, time.UTC),
		To:             time.Date(2026, 11, 27, 20, 0, 0, 0, time.UTC),
	})

	var want []string
	want = append(want, "25.11.2026..27.11.2026 desc 1")
	for page := 1; page <= 100; page++ {
		want = append(want, fmt.Sprintf("27.11.2026..27.11.2026 desc %d", page))
	}
	// 170 rows beyond the first 1000 are 17 ascending pages plus the margin, read from the last page down.
	for page := 19; page >= 1; page-- {
		want = append(want, fmt.Sprintf("27.11.2026..27.11.2026 asc %d", page))
	}
	want = append(want, "26.11.2026..26.11.2026 desc 1", "25.11.2026..25.11.2026 desc 1")
	require.Equal(t, want, registry.requests)
}

func TestSmallWindowStaysOneRequestPerPage(t *testing.T) {
	connector, registry := newRegistry(t, map[string]int{"25.11.2026..27.11.2026": 25})
	pages := readAll(t, connector, source.ListQuery{
		Mode: entities.ProcurementPollIncremental,
		From: time.Date(2026, 11, 25, 5, 0, 0, 0, time.UTC),
		To:   time.Date(2026, 11, 27, 20, 0, 0, 0, time.UTC),
	})
	require.Equal(t, 3, pages)
	require.Equal(t, []string{
		"25.11.2026..27.11.2026 desc 1", "25.11.2026..27.11.2026 desc 2", "25.11.2026..27.11.2026 desc 3",
	}, registry.requests)
}

func TestSingleBigDayEndsAfterItsTail(t *testing.T) {
	connector, registry := newRegistry(t, map[string]int{
		"27.11.2026..27.11.2026": 1005,
	})
	registry.totals["27.11.2026..27.11.2026"] = 1005
	readAll(t, connector, source.ListQuery{
		Mode: entities.ProcurementPollIncremental,
		From: time.Date(2026, 11, 27, 5, 0, 0, 0, time.UTC),
		To:   time.Date(2026, 11, 27, 20, 0, 0, 0, time.UTC),
	})
	require.Equal(t, "27.11.2026..27.11.2026 desc 1", registry.requests[0])
	require.Equal(t, "27.11.2026..27.11.2026 asc 1", registry.requests[len(registry.requests)-1])
	require.Equal(t, "27.11.2026..27.11.2026 asc 3", registry.requests[101])
}

func TestUnboundedWindowIsNotSliced(t *testing.T) {
	connector, registry := newRegistry(t, map[string]int{"..": 1500})
	page, err := connector.List(t.Context(), source.ListQuery{})
	require.NoError(t, err)
	require.Equal(t, "2", page.NextCursor)
	require.Len(t, registry.requests, 1)
}

func TestInvalidCursorIsRejected(t *testing.T) {
	connector, registry := newRegistry(t, nil)
	invalid := []string{
		"x", "0", "2026-11-27|up|1", "2026-13-40|desc|1", "2026-11-27|desc|0",
		"2026-11-27|desc|101", "2026-11-27|desc", "2026-11-27|desc|1|2",
	}
	for _, cursor := range invalid {
		_, err := connector.List(t.Context(), source.ListQuery{Cursor: cursor})
		require.Error(t, err, cursor)
	}
	require.Empty(t, registry.requests)
}

// The manager switches its newest-first early stop off for good at the first row newer than the previous
// one (publicationOrder.reached), so the connector must not return repeats or rows out of order.
func TestDaySlicingNeverReturnsRowsNewerThanPreviousOnes(t *testing.T) {
	connector, _ := newRegistry(t, map[string]int{"27.11.2026..27.11.2026": 1170})
	query := source.ListQuery{
		Mode: entities.ProcurementPollIncremental,
		From: time.Date(2026, 11, 27, 5, 0, 0, 0, time.UTC),
		To:   time.Date(2026, 11, 27, 20, 0, 0, 0, time.UTC),
	}
	seen := make(map[string]bool)
	var previous *time.Time
	for range 400 {
		page, err := connector.List(t.Context(), query)
		require.NoError(t, err)
		for _, row := range page.Observations {
			require.False(t, seen[row.Number], "row %s was returned twice", row.Number)
			seen[row.Number] = true
			require.NotNil(t, row.PublishedAt)
			if previous != nil {
				require.False(t, row.PublishedAt.After(*previous), "row %s is newer than the previous one", row.Number)
			}
			previous = row.PublishedAt
		}
		if page.End {
			break
		}
		query.Cursor = page.NextCursor
	}
	require.Len(t, seen, 1170)
}

func TestParsePriceHandlesCurrencySuffixes(t *testing.T) {
	for text, want := range map[string]string{
		"58 410.18 RUB":                     "58410.18",
		"58 410.18 RUB (НДС 20%)":           "58410.18",
		"15\u00a0000 руб. (в т.ч. НДС 20%)": "15000",
		"Цена 1 200,50 руб. за 2 шт":        "1200.50",
		"1 200,50 руб.":                     "1200.50",
		"15 000 руб.":                       "15000",
		"0.00 RUB":                          "",
		"":                                  "",
		"цена не указана":                   "",
	} {
		got := parsePrice(text)
		if want == "" {
			require.Nil(t, got, text)
			continue
		}
		require.NotNil(t, got, text)
		require.Equal(t, want, *got, text)
	}
}

func TestMissingTotalIsLoggedAndPollContinues(t *testing.T) {
	var logs strings.Builder
	connector, _ := newRegistry(t, map[string]int{"25.11.2026..27.11.2026": 5})
	connector.log = slog.New(slog.NewTextHandler(&logs, nil))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<div class="mte-grid"><table>` +
			`<tr><td><a href="/44/procedure/zmo/1">T</a></td></tr></table>` +
			`<ul class="pagination"><li class="active"><span>1</span></li>` +
			`<li class="disabled"><span>→</span></li></ul></div>`))
	}))
	t.Cleanup(server.Close)
	endpoint, err := url.Parse(server.URL)
	require.NoError(t, err)
	connector.endpoint = endpoint
	connector.client = server.Client()

	page, err := connector.List(t.Context(), source.ListQuery{
		Mode: entities.ProcurementPollIncremental,
		From: time.Date(2026, 11, 25, 5, 0, 0, 0, time.UTC),
		To:   time.Date(2026, 11, 27, 20, 0, 0, 0, time.UTC),
	})
	require.NoError(t, err)
	require.True(t, page.End)
	require.Contains(t, logs.String(), "no readable total")
}

func TestEmptyDayDoesNotWarnAboutMissingTotal(t *testing.T) {
	var logs strings.Builder
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<div class="mte-grid"><table>` +
			`<tr><td class="mte-grid-notfound">Данных не найдено</td></tr>` +
			`</table><div class="mte-grid-paginator"></div></div>`))
	}))
	t.Cleanup(server.Close)
	endpoint, err := url.Parse(server.URL)
	require.NoError(t, err)
	connector := New(server.Client(), endpoint)
	connector.log = slog.New(slog.NewTextHandler(&logs, nil))

	page, err := connector.List(t.Context(), source.ListQuery{
		Mode:           entities.ProcurementPollBootstrap,
		PublishedSince: time.Date(2026, 11, 25, 5, 0, 0, 0, time.UTC),
		To:             time.Date(2026, 11, 27, 20, 0, 0, 0, time.UTC),
		Cursor:         "2026-11-27|desc|1",
	})
	require.NoError(t, err)
	require.Equal(t, "2026-11-26|desc|1", page.NextCursor)
	require.Empty(t, logs.String())
}
