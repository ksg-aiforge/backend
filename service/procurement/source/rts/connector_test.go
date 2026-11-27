package rts

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source"
)

func TestCardRecognizesOpenForSubmissions(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<meta itemprop="price" content="999.00"><div class="card-item">
			<a href="https://market-lk.rts-tender.ru/Handler.ashx?Id=10913584">Original</a>
			<div data-annotation="PurchaseName">Test procurement</div>
			<div class="card-item__properties-cell" itemprop="priceSpecification">
				<meta itemprop="price" content="1400000.00">
				<meta itemprop="priceCurrency" content="RUB">
				<div class="card-item__properties-name">Начальная цена</div>
				<div class="card-item__properties-desc">1 400 000,00 ₽</div>
			</div>
			<div class="card-item__properties-cell">
				<div class="card-item__properties-name">Статус</div>
				<div class="card-item__properties-desc">Прием заявок</div>
			</div></div>`))
	}))
	t.Cleanup(server.Close)
	endpoint, err := url.Parse(server.URL)
	require.NoError(t, err)

	card, err := New(server.Client(), endpoint).Card(t.Context(), source.CardQuery{
		Key:     entities.ProcurementKey{Source: ID, ExternalID: "10913584"},
		CardURL: server.URL + "/search/number/l15462458-3-9-1/",
	})
	require.NoError(t, err)
	require.Equal(t, entities.ProcurementStatusOpen, card.Record.Status)
	require.Equal(t, "Прием заявок", card.Record.OriginalStatus)
	require.NotNil(t, card.Record.InitialPrice)
	require.Equal(t, "1400000.00", *card.Record.InitialPrice)
	require.Equal(t, "RUB", card.Record.Currency)
}

func TestRTSRecognizesClosedProcedurePhases(t *testing.T) {
	endpoint, err := url.Parse(DefaultURL)
	require.NoError(t, err)
	connector := New(http.DefaultClient, endpoint)

	for _, original := range []string{"Рассмотрение заявок", "Завершен", "Заключение договоров", "Отменена", "Отменен"} {
		t.Run(original, func(t *testing.T) {
			root, parseErr := source.ParseHTML([]byte(`<div class="card-item">
				<div class="card-item__properties-cell">
					<div class="card-item__properties-name">Статус</div>
					<div class="card-item__properties-desc">` + original + `</div>
				</div></div>`))
			require.NoError(t, parseErr)

			summary := connector.summary(root)
			require.Equal(t, entities.ProcurementStatusClosed, summary.Status)
			require.Equal(t, original, summary.OriginalStatus)
		})
	}
}

const searchPageSize = 10

// searchServer imitates the aggregator: the home page hands out the XSRF cookie and the ajax search requires it.
type searchServer struct {
	*httptest.Server

	token     atomic.Value
	homeHits  atomic.Int32
	skips     []int
	bodies    []map[string]any
	respond   func(w http.ResponseWriter, skip int)
	cardsHits atomic.Int32
}

func newSearchServer(t *testing.T, respond func(w http.ResponseWriter, skip int)) *searchServer {
	t.Helper()
	srv := &searchServer{respond: respond}
	srv.token.Store("token-1")
	handler := http.NewServeMux()
	handler.HandleFunc("GET /search/etps/rts-tender/", func(w http.ResponseWriter, _ *http.Request) {
		srv.homeHits.Add(1)
		http.SetCookie(w, &http.Cookie{Name: "XSRF-TOKEN", Value: srv.token.Load().(string), Path: "/"})
		http.SetCookie(w, &http.Cookie{Name: "session", Value: "abc", Path: "/"})
		_, _ = w.Write([]byte("<html></html>"))
	})
	handler.HandleFunc("POST /search/ajax/search", func(w http.ResponseWriter, r *http.Request) {
		cookie, err := r.Cookie("session")
		if r.Header.Get("X-Xsrf-Token") != srv.token.Load().(string) || err != nil || cookie.Value != "abc" {
			http.Error(w, "bad xsrf", http.StatusBadRequest)
			return
		}
		var body map[string]any
		if decodeErr := json.NewDecoder(r.Body).Decode(&body); decodeErr != nil {
			http.Error(w, "bad body", http.StatusBadRequest)
			return
		}
		srv.bodies = append(srv.bodies, body)
		skip := int(body["skip"].(float64))
		srv.skips = append(srv.skips, skip)
		srv.respond(w, skip)
	})
	handler.HandleFunc("GET /search/number/", func(w http.ResponseWriter, _ *http.Request) {
		srv.cardsHits.Add(1)
		http.NotFound(w, nil)
	})
	srv.Server = httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	return srv
}

func (s *searchServer) connector(t *testing.T) *Connector {
	t.Helper()
	endpoint, err := url.Parse(s.URL)
	require.NoError(t, err)

	return New(s.Client(), endpoint)
}

func fixturePage(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile("testdata/search-ajax.html")
	require.NoError(t, err)

	return data
}

func TestListSearchesSmallProcurementsOpenForSubmissions(t *testing.T) {
	page := fixturePage(t)
	srv := newSearchServer(t, func(w http.ResponseWriter, _ int) { _, _ = w.Write(page) })

	result, err := srv.connector(t).List(t.Context(), source.ListQuery{})
	require.NoError(t, err)
	require.False(t, result.End)
	require.NotEmpty(t, result.NextCursor)
	require.NotEmpty(t, result.Raw)
	require.Equal(t, []int{0}, srv.skips)
	filter := srv.bodies[0]["filter"].(map[string]any)
	require.Equal(t, true, filter["isSearchZMO"])
	require.Equal(t, false, filter["isSearch44"])
	require.Equal(t, false, filter["isSearch223"])
	require.Equal(t, false, filter["isSearchCOM"])
	require.Equal(t, []any{float64(1)}, filter["notificationStatuses"])
	require.Equal(t, "PublishDate", srv.bodies[0]["sort"])
	require.InDelta(t, float64(searchPageSize), srv.bodies[0]["top"], 0)
	require.Equal(t, int32(0), srv.cardsHits.Load(), "status comes from the filter, not from cards")

	require.Len(t, result.Observations, 7, "ten cards, three of them are not RTS procurements")
	first := result.Observations[0]
	require.Equal(t, entities.ProcurementKey{Source: ID, ExternalID: "10923661"}, first.Key)
	require.Equal(t, "10923661", first.Number)
	require.Equal(t, "b2b-center", first.Channel)
	require.Equal(t, srv.URL+"/search/number/l15472748-3-9-1/", first.CardURL)
	require.Contains(t, first.URL, "market-lk.rts-tender.ru")
	require.NotEmpty(t, first.Title)
	require.NotNil(t, first.PublishedAt)
	require.NotNil(t, first.Deadline)
	require.Equal(t, entities.ProcurementStatusOpen, first.Status)
	require.Equal(t, "Прием заявок", first.OriginalStatus)
	for _, record := range result.Observations {
		require.Equal(t, entities.ProcurementStatusOpen, record.Status)
	}
}

func TestListPagesBySkipAndStopsAtLastPage(t *testing.T) {
	srv := newSearchServer(t, func(w http.ResponseWriter, skip int) {
		_, _ = io.WriteString(w, searchResults(100, 123, skip))
	})
	connector := srv.connector(t)

	var result source.ListPage
	for _, bounds := range [][2]int{{100, 110}, {110, 118}, {118, 123}} {
		var err error
		result, err = connector.List(t.Context(), source.ListQuery{Cursor: result.NextCursor})
		require.NoError(t, err)
		require.Len(t, result.Observations, bounds[1]-bounds[0])
		for i, card := range result.Observations {
			require.Equal(t, strconv.Itoa(bounds[0]+i), card.Key.ExternalID)
		}
		require.Equal(t, bounds[1] == 123, result.End)
	}

	require.Empty(t, result.NextCursor)
	require.Equal(t, []int{0, 8, 16}, srv.skips)
}

func TestListRejectsInvalidCursor(t *testing.T) {
	for _, value := range []string{
		"2",
		"rts1:broken",
		`rts1:{"skip":-8,"previous":[]}`,
		`rts1:{"skip":8,"previous":[]}`,
		`rts1:{"skip":1,"previous":["a","b","c","d","e","f","g","h","i","j"]}`,
		`rts1:{"skip":8,"previous":["a","b","c","d","e","f","g","h","i","i"]}`,
	} {
		t.Run(value, func(t *testing.T) {
			srv := newSearchServer(t, func(http.ResponseWriter, int) { t.Error("unexpected search request") })
			_, err := srv.connector(t).List(t.Context(), source.ListQuery{Cursor: value})
			require.ErrorContains(t, err, "invalid RTS list cursor")
			require.Zero(t, srv.homeHits.Load())
		})
	}
}

func TestListReusesSessionAndRefreshesRejectedToken(t *testing.T) {
	srv := newSearchServer(t, func(w http.ResponseWriter, skip int) {
		_, _ = io.WriteString(w, searchResults(100, 130, skip))
	})
	connector := srv.connector(t)

	result, err := connector.List(t.Context(), source.ListQuery{})
	require.NoError(t, err)
	result, err = connector.List(t.Context(), source.ListQuery{Cursor: result.NextCursor})
	require.NoError(t, err)
	require.Equal(t, int32(1), srv.homeHits.Load(), "the XSRF session is reused between pages")

	srv.token.Store("token-2")
	_, err = connector.List(t.Context(), source.ListQuery{Cursor: result.NextCursor})
	require.NoError(t, err)
	require.Equal(t, int32(2), srv.homeHits.Load(), "a rejected token is refreshed once")
	require.Equal(t, []int{0, 8, 16}, srv.skips)
}

func TestListRequiresXSRFCookie(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("<html></html>"))
	}))
	t.Cleanup(server.Close)
	endpoint, err := url.Parse(server.URL)
	require.NoError(t, err)

	result, err := New(server.Client(), endpoint).List(t.Context(), source.ListQuery{})
	require.ErrorContains(t, err, "XSRF")
	require.Empty(t, result.Observations)
	require.False(t, result.End)
	require.Empty(t, result.NextCursor)
}

func TestOversizedListIdentifiesPage(t *testing.T) {
	srv := newSearchServer(t, func(w http.ResponseWriter, skip int) {
		if skip != 1536 {
			http.NotFound(w, nil)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, strings.Repeat(" ", (32<<20)+1))
	})

	page, err := srv.connector(t).
		List(t.Context(), source.ListQuery{Cursor: `rts1:{"skip":1536,"previous":["a","b","c","d","e","f","g","h","i","j"]}`})
	require.ErrorIs(t, err, source.ErrBodyTooLarge)
	require.ErrorContains(t, err, "reading RTS list page 193")
	require.ErrorContains(t, err, "33554432")
	require.ErrorContains(t, err, "text/html")
	require.Empty(t, page.NextCursor)
	require.Empty(t, page.Observations)
	require.False(t, page.End)
}

func TestTruncatedListCannotCompletePoll(t *testing.T) {
	srv := newSearchServer(t, func(w http.ResponseWriter, _ int) {
		_, _ = w.Write([]byte(`<input id="AllCount" name="AllCount" value="89">
			<div class="card-item"><a href="https://market-lk.rts-tender.ru/path?Id=123">Test</a></div>`))
	})

	result, err := srv.connector(t).List(t.Context(), source.ListQuery{})
	require.ErrorContains(t, err, "fewer cards")
	require.False(t, result.End)
	require.Empty(t, result.NextCursor)
	require.Empty(t, result.Observations)
}

func TestListWithoutResultCountFails(t *testing.T) {
	srv := newSearchServer(t, func(w http.ResponseWriter, _ int) {
		_, _ = w.Write([]byte(`<div class="card-item"></div>`))
	})

	result, err := srv.connector(t).List(t.Context(), source.ListQuery{})
	require.ErrorContains(t, err, "result count")
	require.False(t, result.End)
	require.Empty(t, result.NextCursor)
}

func TestListTemporaryFailureKeepsCursor(t *testing.T) {
	srv := newSearchServer(t, func(w http.ResponseWriter, _ int) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte("busy"))
	})

	result, err := srv.connector(t).List(t.Context(), source.ListQuery{})
	var statusErr *source.HTTPError
	require.ErrorAs(t, err, &statusErr)
	require.Equal(t, http.StatusServiceUnavailable, statusErr.Status)
	require.Empty(t, result.NextCursor)
	require.Empty(t, result.Observations)
	require.False(t, result.End)
}

func TestCardParsesPositionsFromNameCell(t *testing.T) {
	page, err := os.ReadFile("testdata/card.html")
	require.NoError(t, err)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(page)
	}))
	t.Cleanup(server.Close)
	endpoint, err := url.Parse(server.URL)
	require.NoError(t, err)

	card, err := New(server.Client(), endpoint).Card(t.Context(), source.CardQuery{
		Key:     entities.ProcurementKey{Source: ID, ExternalID: "10923661"},
		CardURL: server.URL + "/search/number/l15472748-3-9-1/",
	})
	require.NoError(t, err)
	require.Len(t, card.Record.Lots, 1)
	require.Empty(t, card.Record.Lots[0].ID)
	require.NotNil(t, card.Record.InitialPrice)
	require.Equal(t, "46332.00", *card.Record.InitialPrice)
	require.Equal(t, "RUB", card.Record.Currency)
	items := card.Record.Lots[0].Items
	require.Len(t, items, 1)
	require.Contains(t, items[0].Name, "Kaspersky")
	require.NotContains(t, items[0].Name, "1.")
	require.Equal(t, "58.29.11.000", items[0].OKPD2)
	require.Contains(t, items[0].Description, "Системы операционные на электронном носителе")
	require.Contains(t, items[0].Description, "запрет")
}

func TestParsePositionsSkipsRowsWithoutName(t *testing.T) {
	root, err := source.ParseHTML([]byte(`<table class="tru-position-table">
		<tr><td></td><td class="position-counter">1.</td><td>Лицензия на ПО</td></tr>
		<tr class="card-table__additional-info"><td></td><td></td><td class="okpd2">
			<span class="okpd2-code">62.01.29.000</span>
			<div class="okpd2-state-wrap"><p class="okpd2-state okpd2-state__limitation">ограничение</p></div>
		</td></tr>
		<tr><td></td><td class="position-counter">2.</td><td></td></tr>
		<tr><td></td><td class="position-counter">3.</td><td>Поддержка</td></tr>
	</table>`))
	require.NoError(t, err)

	items := parsePositions(root)
	require.Len(t, items, 2)
	require.Equal(t, "Лицензия на ПО", items[0].Name)
	require.Equal(t, "62.01.29.000", items[0].OKPD2)
	require.Contains(t, items[0].Description, "ограничение")
	require.Equal(t, "Поддержка", items[1].Name)
	require.Empty(t, items[1].OKPD2)
}

func TestParsePositionsIgnoresOrphanMetadata(t *testing.T) {
	root, err := source.ParseHTML([]byte(`<table class="tru-position-table">
		<tr><td></td><td class="position-counter">1.</td><td>Поставка бумаги</td></tr>
		<tr class="card-table__additional-info"><td><span class="okpd2-code">17.12.14.110</span></td></tr>
		<tr><td></td><td class="position-counter">2.</td><td></td></tr>
		<tr class="card-table__additional-info"><td><span class="okpd2-code">58.29.50.000</span></td></tr>
		<tr><td></td><td class="position-counter">3.</td><td>Поставка картона</td></tr>
	</table><table class="tru-position-table">
		<tr class="card-table__additional-info"><td><span class="okpd2-code">58.29.11.000</span></td></tr>
	</table>`))
	require.NoError(t, err)
	require.Equal(t, []entities.ProcurementItem{
		{Name: "Поставка бумаги", OKPD2: "17.12.14.110"},
		{Name: "Поставка картона"},
	}, parsePositions(root))
}

func TestListPreservesExplicitAwaitingStatus(t *testing.T) {
	srv := newSearchServer(t, func(w http.ResponseWriter, _ int) {
		_, _ = io.WriteString(w, `<input name="AllCount" value="1"><div class="card-item">
			<a href="/search/number/l10923661-3-9-1/">Aggregator card</a>
			<a href="https://market-lk.rts-tender.ru/Handler.ashx?Id=10923661">Original</a>
			<time datetime="2026-11-28T10:00:00+03:00"></time><time datetime="2026-12-01T10:00:00+03:00"></time>
			<div class="card-item__properties-cell">
				<div class="card-item__properties-name">Статус</div>
				<div class="card-item__properties-desc">Ожидает начала приема заявок</div>
			</div>
		</div>`)
	})

	page, err := srv.connector(t).List(t.Context(), source.ListQuery{})
	require.NoError(t, err)
	require.Len(t, page.Observations, 1)
	got := page.Observations[0]
	require.Equal(t, "Ожидает начала приема заявок", got.OriginalStatus)
	require.Equal(t, entities.ProcurementStatusUnknown, got.Status)
	require.NotNil(t, got.Deadline)
	require.Equal(t, time.Date(2026, time.December, 1, 7, 0, 0, 0, time.UTC), *got.Deadline)
	require.Equal(t, entities.ProcurementStatusAwaitingOpen, got.StatusForImport(
		time.Date(2026, time.November, 28, 10, 30, 0, 0, time.UTC),
	))
}

func TestListKeepsOpenCardWhenEarlierCardDisappears(t *testing.T) {
	srv := newSearchServer(t, func(w http.ResponseWriter, skip int) {
		first := 100
		if skip > 0 {
			first++
		}
		_, _ = io.WriteString(w, searchResults(first, 120, skip))
	})
	connector := srv.connector(t)

	first, err := connector.List(t.Context(), source.ListQuery{})
	require.NoError(t, err)
	require.NotEmpty(t, first.NextCursor)
	second, err := connector.List(t.Context(), source.ListQuery{Cursor: first.NextCursor})
	require.NoError(t, err)
	require.NotEmpty(t, second.Observations)
	require.Equal(t, "110", second.Observations[0].Key.ExternalID)
}

func searchResults(first, end, skip int) string {
	var ids []int
	for id := first + skip; id < min(first+skip+searchPageSize, end); id++ {
		ids = append(ids, id)
	}
	return searchPageHTML(end-first, ids)
}

func searchPageHTML(total int, ids []int) string {
	var body strings.Builder
	fmt.Fprintf(&body, `<input name="AllCount" value="%d">`, total)
	for _, id := range ids {
		pathID := max(id, -id)
		fmt.Fprintf(&body, `<div class="card-item"><a href="/search/number/l%d-3-9-1/">Aggregator card</a>`, pathID)
		if id > 0 {
			fmt.Fprintf(&body, `<a href="https://market-lk.rts-tender.ru/Handler.ashx?Id=%d">Original</a>`, id)
		}
		body.WriteString("</div>")
	}
	return body.String()
}

func TestListKeepsNewCardInOverlapAndUsesNonRTSAnchor(t *testing.T) {
	srv := newSearchServer(t, func(w http.ResponseWriter, skip int) {
		if skip == 0 {
			_, _ = io.WriteString(w, searchPageHTML(18, []int{100, 101, 102, 103, 104, 105, 106, 107, 108, -109}))
			return
		}
		_, _ = io.WriteString(w, searchPageHTML(18, []int{200, -109, 110, 111, 112, 113, 114, 115, 116, 117}))
	})
	connector := srv.connector(t)

	first, err := connector.List(t.Context(), source.ListQuery{})
	require.NoError(t, err)
	require.Len(t, first.Observations, 9)
	second, err := connector.List(t.Context(), source.ListQuery{Cursor: first.NextCursor})
	require.NoError(t, err)
	require.True(t, second.End)
	require.Len(t, second.Observations, 9)
	require.Equal(t, "200", second.Observations[0].Key.ExternalID)
	require.Equal(t, "110", second.Observations[1].Key.ExternalID)
}

func TestListKeepsProgressWhenLastCardDisappears(t *testing.T) {
	srv := newSearchServer(t, func(w http.ResponseWriter, skip int) {
		if skip == 0 {
			_, _ = io.WriteString(w, searchResults(100, 118, 0))
			return
		}
		_, _ = io.WriteString(w, searchPageHTML(17, []int{108, 110, 111, 112, 113, 114, 115, 116, 117}))
	})
	connector := srv.connector(t)

	first, err := connector.List(t.Context(), source.ListQuery{})
	require.NoError(t, err)
	last, err := connector.List(t.Context(), source.ListQuery{Cursor: first.NextCursor})
	require.NoError(t, err)
	require.True(t, last.End)
	require.Len(t, last.Observations, 8)
	require.Equal(t, "110", last.Observations[0].Key.ExternalID)
}

func TestListRejectsAmbiguousCardIdentity(t *testing.T) {
	body := `<input name="AllCount" value="1"><div class="card-item">
		<a href="/search/number/a/">Aggregator card</a>
		<a href="/search/number/b/?from=list">Another aggregator card</a>
		<a href="https://market-lk.rts-tender.ru/Handler.ashx?Id=1">Original</a>
	</div>`
	srv := newSearchServer(t, func(w http.ResponseWriter, _ int) { _, _ = io.WriteString(w, body) })

	page, err := srv.connector(t).List(t.Context(), source.ListQuery{})
	require.ErrorContains(t, err, "IDs are missing or repeated")
	require.False(t, page.End)
	require.Empty(t, page.NextCursor)
	require.Empty(t, page.Observations)
}

func TestListFinishesWhenOnlyOverlapRemains(t *testing.T) {
	srv := newSearchServer(t, func(w http.ResponseWriter, skip int) {
		end := 118
		if skip > 0 {
			end = 110
		}
		_, _ = io.WriteString(w, searchResults(100, end, skip))
	})
	connector := srv.connector(t)

	first, err := connector.List(t.Context(), source.ListQuery{})
	require.NoError(t, err)
	last, err := connector.List(t.Context(), source.ListQuery{Cursor: first.NextCursor})
	require.NoError(t, err)
	require.True(t, last.End)
	require.Empty(t, last.Observations)
	require.Empty(t, last.NextCursor)
}

func TestListRejectsBrokenContinuation(t *testing.T) {
	for name, test := range map[string]struct {
		ids  []int
		want string
	}{
		"lost_overlap":  {[]int{110, 111, 112, 113, 114, 115, 116, 117, 118, 119}, "lost its overlap"},
		"reordered":     {[]int{109, 108, 110, 111, 112, 113, 114, 115, 116, 117}, "reordered"},
		"duplicate":     {[]int{108, 109, 110, 111, 112, 113, 114, 115, 116, 116}, "IDs are missing or repeated"},
		"ignored_skip":  {[]int{200, 101, 102, 103, 104, 105, 106, 107, 108, 109}, "lost its overlap"},
		"too_many_rows": {[]int{108, 109, 110, 111, 112, 113, 114, 115, 116, 117, 118}, "more cards"},
	} {
		t.Run(name, func(t *testing.T) {
			srv := newSearchServer(t, func(w http.ResponseWriter, skip int) {
				if skip == 0 {
					_, _ = io.WriteString(w, searchResults(100, 118, 0))
					return
				}
				_, _ = io.WriteString(w, searchPageHTML(18, test.ids))
			})
			connector := srv.connector(t)

			first, err := connector.List(t.Context(), source.ListQuery{})
			require.NoError(t, err)
			next, err := connector.List(t.Context(), source.ListQuery{Cursor: first.NextCursor})
			require.ErrorContains(t, err, test.want)
			require.False(t, next.End)
			require.Empty(t, next.NextCursor)
			require.Empty(t, next.Observations)
		})
	}
}

func TestListEmptyFirstPageIsNotEndOfResults(t *testing.T) {
	tests := map[string]string{
		"no_cards":   `<input id="AllCount" name="AllCount" value="89">`,
		"zero_total": `<input id="AllCount" name="AllCount" value="0">`,
	}
	for name, body := range tests {
		t.Run(name, func(t *testing.T) {
			srv := newSearchServer(t, func(w http.ResponseWriter, _ int) { _, _ = io.WriteString(w, body) })

			result, err := srv.connector(t).List(t.Context(), source.ListQuery{})
			require.ErrorContains(t, err, "first page")
			require.False(t, result.End)
			require.Empty(t, result.NextCursor)
			require.Empty(t, result.Observations)
		})
	}
}

func TestListDropsSessionAfterUnexpectedResponse(t *testing.T) {
	page := fixturePage(t)
	var calls atomic.Int32
	srv := newSearchServer(t, func(w http.ResponseWriter, _ int) {
		if calls.Add(1) == 1 {
			_, _ = io.WriteString(w, "<html>captcha</html>")
			return
		}
		_, _ = w.Write(page)
	})
	connector := srv.connector(t)

	_, err := connector.List(t.Context(), source.ListQuery{})
	require.Error(t, err)
	result, err := connector.List(t.Context(), source.ListQuery{})
	require.NoError(t, err)
	require.NotEmpty(t, result.Observations)
	require.Equal(t, int32(2), srv.homeHits.Load(), "the session is read again after an unexpected response")
}

func TestListRejectsRepeatedPage(t *testing.T) {
	page := fixturePage(t)
	srv := newSearchServer(t, func(w http.ResponseWriter, _ int) { _, _ = w.Write(page) })
	connector := srv.connector(t)

	first, err := connector.List(t.Context(), source.ListQuery{})
	require.NoError(t, err)
	result, err := connector.List(t.Context(), source.ListQuery{Cursor: first.NextCursor})
	require.ErrorContains(t, err, "lost its overlap")
	require.False(t, result.End)
	require.Empty(t, result.NextCursor)
	require.Empty(t, result.Observations)
}

func TestListLogsSkippedCards(t *testing.T) {
	page := fixturePage(t)
	var logs bytes.Buffer
	srv := newSearchServer(t, func(w http.ResponseWriter, _ int) { _, _ = w.Write(page) })
	connector := srv.connector(t)
	connector.logger = slog.New(slog.NewTextHandler(&logs, nil))

	_, err := connector.List(t.Context(), source.ListQuery{})
	require.NoError(t, err)
	require.Contains(t, logs.String(), "skipped=3")
	require.Contains(t, logs.String(), "cards=10")
}

func TestListReadsLargePageBetweenNormalResponses(t *testing.T) {
	srv := newSearchServer(t, func(w http.ResponseWriter, skip int) {
		w.Header().Set("Content-Type", "text/html")
		body := []byte(searchResults(100, 130, skip))
		if skip != 8 {
			_, _ = w.Write(body)
			return
		}
		w.Header().Set("Content-Encoding", "gzip")
		compressed := gzip.NewWriter(w)
		_, _ = compressed.Write(body)
		_, _ = io.WriteString(compressed, strings.Repeat(" ", (32<<20)-len(body)))
		_ = compressed.Close()
	})
	connector := srv.connector(t)

	result, err := connector.List(t.Context(), source.ListQuery{})
	require.NoError(t, err)
	require.NotEmpty(t, result.NextCursor)
	result, err = connector.List(t.Context(), source.ListQuery{Cursor: result.NextCursor})
	require.NoError(t, err)
	require.Len(t, result.Raw, 32<<20)
	require.NotEmpty(t, result.Observations)
	require.NotEmpty(t, result.NextCursor)
	result, err = connector.List(t.Context(), source.ListQuery{Cursor: result.NextCursor})
	require.NoError(t, err)
	require.Less(t, len(result.Raw), 1<<20)
}

func TestListKeepsDefaultLimitForHTTPError(t *testing.T) {
	srv := newSearchServer(t, func(w http.ResponseWriter, _ int) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, strings.Repeat(" ", (8<<20)+1))
	})

	result, err := srv.connector(t).List(t.Context(), source.ListQuery{})
	var upstream *source.HTTPError
	require.ErrorAs(t, err, &upstream)
	require.Equal(t, http.StatusServiceUnavailable, upstream.Status)
	require.Len(t, result.Raw, 8<<20)
	require.Empty(t, result.NextCursor)
}
