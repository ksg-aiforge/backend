package rts

import (
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source"
)

func TestRTSOriginalIdentity(t *testing.T) {
	handler := http.NewServeMux()
	handler.HandleFunc("GET /search/etps/rts-tender/", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(
			[]byte(`<input name="Page" value="1"><input name="PageSize" value="20"><input name="AllCount" value="1">
			<div class="card-item">
			<a href="https://market-lk.rts-tender.ru/Handler.ashx?Id=10914444">Original</a>
			<div class="card-item__title" data-annotation="PurchaseName">Test procurement</div>
			<div class="card-item__info-main"><time datetime="26.11.2026 10:29:26 +03:00">Date</time></div>
			<div class="card-item__info-end-date"><time datetime="02.12.2026 10:30:00 +03:00">Deadline</time></div>
			<a class="card-item__button" href="/search/number/l15463332-3-9-1/">Details</a>
		</div>`),
		)
	})
	handler.HandleFunc("GET /search/number/l15463332-3-9-1/", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<div class="card-item">
			<a href="https://market-lk.rts-tender.ru/Handler.ashx?Id=10914444">Original</a>
			<div data-annotation="PurchaseName">Test procurement</div>
			<div class="card-item__properties-cell">
				<div class="card-item__properties-name">Статус</div>
				<div class="card-item__properties-desc">Прием заявок</div>
			</div></div>`))
	})
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	endpoint, err := url.Parse(server.URL)
	require.NoError(t, err)

	page, err := New(server.Client(), endpoint).List(t.Context(), source.ListQuery{})
	require.NoError(t, err)
	require.Len(t, page.Observations, 1)
	got := page.Observations[0]
	require.Equal(t, "10914444", got.Key.ExternalID)
	require.Equal(t, "10914444", got.Number)
	require.Equal(t, "b2b-center", got.Channel)
	require.Equal(t, "https://market-lk.rts-tender.ru/Handler.ashx?Id=10914444", got.URL)
	require.Equal(t, server.URL+"/search/number/l15463332-3-9-1/", got.CardURL)
	require.NotNil(t, got.Deadline)
	require.Equal(t, entities.ProcurementStatusOpen, got.Status)
	require.Equal(t, "Прием заявок", got.OriginalStatus)
}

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

func TestOversizedListIdentifiesPage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") != "193" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, strings.Repeat(" ", (32<<20)+1))
	}))
	t.Cleanup(server.Close)
	endpoint, err := url.Parse(server.URL)
	require.NoError(t, err)

	page, err := New(server.Client(), endpoint).List(t.Context(), source.ListQuery{Cursor: "193"})
	require.ErrorIs(t, err, source.ErrBodyTooLarge)
	require.ErrorContains(t, err, "reading RTS list page 193")
	require.ErrorContains(t, err, "33554432")
	require.ErrorContains(t, err, "text/html")
	require.Empty(t, page.NextCursor)
	require.Empty(t, page.Observations)
	require.False(t, page.End)
}

func TestTruncatedListCannotCompletePoll(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(
			[]byte(`<div class="card-item"><a href="https://market-lk.rts-tender.ru/path?Id=123">Test</a></div>`),
		)
	}))
	t.Cleanup(server.Close)
	endpoint, err := url.Parse(server.URL)
	require.NoError(t, err)
	result, err := New(server.Client(), endpoint).List(t.Context(), source.ListQuery{})
	require.Error(t, err)
	require.False(t, result.End)
}

func TestListPublishesOnlyConfirmedStatuses(t *testing.T) {
	tests := []struct {
		name       string
		httpStatus int
		wantError  bool
	}{
		{name: "missing_status", httpStatus: http.StatusOK},
		{name: "removed_card", httpStatus: http.StatusGone},
		{name: "temporary_failure", httpStatus: http.StatusServiceUnavailable, wantError: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			handler := http.NewServeMux()
			handler.HandleFunc("GET /search/etps/rts-tender/", func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`
					<input name="Page" value="1"><input name="PageSize" value="1"><input name="AllCount" value="2">
					<div class="card-item">
					<a href="https://market-lk.rts-tender.ru/Handler.ashx?Id=10917953">Original</a>
					<div data-annotation="PurchaseName">Test procurement</div>
					<a href="/search/number/l15466928-3-9-1/">Details</a>
					</div>`))
			})
			handler.HandleFunc("GET /search/number/l15466928-3-9-1/", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.httpStatus)
				_, _ = w.Write([]byte(`<div class="card-item">
					<a href="https://market-lk.rts-tender.ru/Handler.ashx?Id=10917953">Original</a>
					<div data-annotation="PurchaseName">Test procurement</div></div>`))
			})
			server := httptest.NewServer(handler)
			t.Cleanup(server.Close)
			endpoint, err := url.Parse(server.URL)
			require.NoError(t, err)

			page, err := New(server.Client(), endpoint).List(t.Context(), source.ListQuery{})
			require.NotEmpty(t, page.Raw)
			require.Empty(t, page.Observations)
			require.False(t, page.End)
			if tt.wantError {
				var statusErr *source.HTTPError
				require.ErrorAs(t, err, &statusErr)
				require.Equal(t, tt.httpStatus, statusErr.Status)
				require.Empty(t, page.NextCursor)
				return
			}
			require.NoError(t, err)
			require.Equal(t, "2", page.NextCursor)
		})
	}
}

func TestRTSListReadsLargePageBetweenNormalResponses(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		page := request.URL.Query().Get("page")
		body := fmt.Sprintf(`<input name="Page" value="%s"><input name="PageSize" value="1">
			<input name="AllCount" value="200"><div class="card-item">
			<a href="https://market-lk.rts-tender.ru/Handler.ashx?Id=%s">Original</a>
			<div data-annotation="PurchaseName">Procurement</div>
			<div class="card-item__properties-cell">
				<div class="card-item__properties-name">Статус</div>
				<div class="card-item__properties-desc">Прием заявок</div>
			</div></div>`, page, page)
		w.Header().Set("Content-Type", "text/html")
		if page != "199" {
			_, _ = io.WriteString(w, body)
			return
		}
		w.Header().Set("Content-Encoding", "gzip")
		compressed := gzip.NewWriter(w)
		_, _ = io.WriteString(compressed, body)
		_, _ = io.WriteString(compressed, strings.Repeat(" ", (32<<20)-len(body)))
		_ = compressed.Close()
	}))
	t.Cleanup(server.Close)
	endpoint, err := url.Parse(server.URL)
	require.NoError(t, err)
	connector := New(server.Client(), endpoint)

	page, err := connector.List(t.Context(), source.ListQuery{Cursor: "198"})
	require.NoError(t, err)
	require.Equal(t, "199", page.NextCursor)
	page, err = connector.List(t.Context(), source.ListQuery{Cursor: page.NextCursor})
	require.NoError(t, err)
	require.Len(t, page.Raw, 32<<20)
	require.Len(t, page.Observations, 1)
	require.Equal(t, "199", page.Observations[0].Key.ExternalID)
	require.Equal(t, "200", page.NextCursor)
	page, err = connector.List(t.Context(), source.ListQuery{Cursor: page.NextCursor})
	require.NoError(t, err)
	require.Len(t, page.Observations, 1)
	require.Less(t, len(page.Raw), 1024)
	require.True(t, page.End)
}

func TestRTSListKeepsDefaultLimitForHTTPError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, strings.Repeat(" ", (8<<20)+1))
	}))
	t.Cleanup(server.Close)
	endpoint, err := url.Parse(server.URL)
	require.NoError(t, err)

	page, err := New(server.Client(), endpoint).List(t.Context(), source.ListQuery{Cursor: "199"})
	var upstream *source.HTTPError
	require.ErrorAs(t, err, &upstream)
	require.Equal(t, http.StatusServiceUnavailable, upstream.Status)
	require.Len(t, page.Raw, 8<<20)
	require.Empty(t, page.NextCursor)
}
