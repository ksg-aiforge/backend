package b2bcenter

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source"
)

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile("testdata/" + name)
	require.NoError(t, err)

	return data
}

func newConnector(t *testing.T, handler http.Handler) *Connector {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	endpoint, err := url.Parse(server.URL)
	require.NoError(t, err)

	return New(server.Client(), endpoint)
}

func TestListWalksQueriesByCursor(t *testing.T) {
	var mu sync.Mutex
	var queries []string
	body := fixture(t, "search-license.json")
	connector := newConnector(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		values := r.URL.Query()
		if r.URL.Path != "/site/api/v1/market-search/" || values.Get("sort") != "date_desc" ||
			values.Get("tab") != "actual" || values.Get("macro_trade_type") != "buy" ||
			values.Get("page_size") != "20" || values.Has("page") {

			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		if values.Has("query") != (len(queries) > 0) {
			http.Error(w, "only the first request has no query", http.StatusBadRequest)
			return
		}
		mu.Lock()
		queries = append(queries, values.Get("query"))
		mu.Unlock()
		_, _ = w.Write(body)
	}))

	cursor, pages := "", 0
	for {
		page, err := connector.List(t.Context(), source.ListQuery{Mode: entities.ProcurementPollIncremental, Cursor: cursor})
		require.NoError(t, err)
		pages++
		require.Len(t, page.Observations, 20)
		if page.End {
			require.Empty(t, page.NextCursor)
			break
		}
		require.Equal(t, strconv.Itoa(pages+1), page.NextCursor)
		cursor = page.NextCursor
	}
	require.Equal(t, searchQueries, queries)
	require.Equal(t, source.Capabilities{StableCursor: true}, connector.Capabilities())
}

func TestListSummaryMapping(t *testing.T) {
	connector := newConnector(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(fixture(t, "search-license.json"))
	}))
	page, err := connector.List(t.Context(), source.ListQuery{})
	require.NoError(t, err)

	first := page.Observations[0]
	require.Equal(t, entities.ProcurementKey{Source: ID, ExternalID: "4701015"}, first.Key)
	require.Equal(t, "4701015", first.Number)
	require.Equal(t, "Выбор поставщика лицензий, услуг технической поддержки, поверки оборудования для Х5", first.Title)
	require.Equal(t, `ПАО "КОРПОРАТИВНЫЙ ЦЕНТР ИКС 5"`, first.CustomerName)
	require.Equal(t, connector.endpoint.String()+"/app/market-next/vybor-postavshchika-litsenzii-uslug-tekhnicheskoi-podderzhki-poverki/tender-4701015/", first.CardURL)
	require.Equal(t, first.CardURL, first.URL)
	require.Equal(t, "2026-11-27T14:21:00Z", first.PublishedAt.Format("2006-01-02T15:04:05Z07:00"))
	require.Equal(t, "2026-12-04T13:00:00Z", first.Deadline.Format("2006-01-02T15:04:05Z07:00"))
	for _, record := range page.Observations {
		require.NotContains(t, record.Title, "<mark>")
		require.NotContains(t, record.CardURL, "#")
	}
}

// listServer answers each search query with its own body, keyed by the query text ("" is the plain newest list).
func listServer(t *testing.T, bodies map[string]string, extra func(*http.ServeMux)) *Connector {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /site/api/v1/market-search/", func(w http.ResponseWriter, r *http.Request) {
		body, ok := bodies[r.URL.Query().Get("query")]
		if !ok {
			http.Error(w, "unexpected query", http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(body))
	})
	if extra != nil {
		extra(mux)
	}

	return newConnector(t, mux)
}

func TestListDeduplicatesAndSkipsBrokenRecords(t *testing.T) {
	connector := listServer(t, map[string]string{"": `{"trades":[
		{"trade_id":7,"description":"A","url":"/market/a/tender-7/#btid=1","date_published":"01.12.2026 10:00","date_actual":"02.12.2020 10:00"},
		{"trade_id":7,"description":"A again","url":"/market/a/tender-7/","date_published":"01.12.2026 10:00"},
		{"trade_id":8,"description":"foreign host","url":"https://example.org/market/a/tender-8/","date_published":"01.12.2026 10:00"},
		{"trade_id":9,"description":"no www","url":"https://b2b-center.ru/market/a/tender-9/","date_published":"01.12.2026 10:00"},
		{"trade_id":10,"description":"not a tender path","url":"/firms/a/10/","date_published":"01.12.2026 10:00"},
		{"trade_id":11,"description":"ID mismatch","url":"/market/a/tender-12/","date_published":"01.12.2026 10:00"},
		{"trade_id":0,"description":"no ID","url":"/market/a/tender-0/","date_published":"01.12.2026 10:00"},
		{"trade_id":13,"description":"good","url":"/app/market-next/b/tender-13/","date_published":"01.12.2026 11:00"}]}`}, nil)

	page, err := connector.List(t.Context(), source.ListQuery{})
	require.NoError(t, err)
	require.Len(t, page.Observations, 2)
	require.Equal(t, "7", page.Observations[0].Number)
	require.Equal(t, "13", page.Observations[1].Number)
	// Deadline in the past: not claimed as open before the card confirms the stage.
	require.Equal(t, entities.ProcurementStatusUnknown, page.Observations[0].Status)
	require.False(t, page.End)
	require.Equal(t, "2", page.NextCursor)
}

func TestListEmptyAndInvalidBodies(t *testing.T) {
	connector := listServer(t, map[string]string{
		"": `{"trades":[]}`, searchQueries[1]: `{"trades":null}`, searchQueries[2]: `not json`,
	}, nil)

	page, err := connector.List(t.Context(), source.ListQuery{})
	require.NoError(t, err)
	require.Empty(t, page.Observations)
	require.Equal(t, "2", page.NextCursor)

	for _, cursor := range []string{"2", "3"} {
		_, err = connector.List(t.Context(), source.ListQuery{Cursor: cursor})
		require.ErrorContains(t, err, "invalid list", cursor)
	}
}

func TestListResumesAndRecoversCursor(t *testing.T) {
	bodies := make(map[string]string)
	for _, text := range searchQueries {
		bodies[text] = `{"trades":[]}`
	}
	connector := listServer(t, bodies, nil)

	page, err := connector.List(t.Context(), source.ListQuery{Cursor: "5"})
	require.NoError(t, err)
	require.Equal(t, "6", page.NextCursor)

	last, err := connector.List(t.Context(), source.ListQuery{Cursor: strconv.Itoa(len(searchQueries))})
	require.NoError(t, err)
	require.True(t, last.End)
	require.Empty(t, last.NextCursor)

	for _, cursor := range []string{"x", "0", "-1", strconv.Itoa(len(searchQueries) + 1), "999"} {
		restarted, listErr := connector.List(t.Context(), source.ListQuery{Cursor: cursor})
		require.NoError(t, listErr, cursor)
		require.Equal(t, "2", restarted.NextCursor, cursor)
	}
}

func TestListFirstQueryIsPlainNewestList(t *testing.T) {
	var got url.Values
	connector := newConnector(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Query()
		_, _ = w.Write([]byte(`{"trades":[]}`))
	}))
	_, err := connector.List(t.Context(), source.ListQuery{})
	require.NoError(t, err)
	require.False(t, got.Has("query"))
	require.Equal(t, "date_desc", got.Get("sort"))
	require.Empty(t, searchQueries[0])
}

func TestListTakesMissingPublicationDateFromCard(t *testing.T) {
	connector := listServer(t, map[string]string{"": `{"trades":[
		{"trade_id":4700941,"description":"dated by card","url":"/market/slug/tender-4700941/"},
		{"trade_id":5,"description":"gone","url":"/market/gone/tender-5/"}]}`},
		func(mux *http.ServeMux) {
			mux.Handle("/market/slug/", cardHandler(t, true))
			mux.HandleFunc("GET /market/gone/tender-5/", func(w http.ResponseWriter, _ *http.Request) {
				http.NotFound(w, nil)
			})
		})

	page, err := connector.List(t.Context(), source.ListQuery{})
	require.NoError(t, err)
	require.Len(t, page.Observations, 1)
	require.Equal(t, "4700941", page.Observations[0].Number)
	require.NotNil(t, page.Observations[0].PublishedAt)
}

func TestListPropagatesHTTPError(t *testing.T) {
	connector := newConnector(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	_, err := connector.List(t.Context(), source.ListQuery{})
	var response *source.HTTPError
	require.ErrorAs(t, err, &response)
	require.Equal(t, http.StatusTooManyRequests, response.Status)
}

func cardHandler(t *testing.T, classic bool) http.Handler {
	t.Helper()
	handler := http.NewServeMux()
	if classic {
		handler.HandleFunc("GET /market/slug/tender-4700941/", func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("action") == "positions" {
				_, _ = w.Write(fixture(t, "tender-classic-positions.html"))
				return
			}
			_, _ = w.Write(fixture(t, "tender-classic.html"))
		})
		return handler
	}
	handler.HandleFunc("GET /app/market-next/slug/tender-4701015/", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(fixture(t, "tender-next.html"))
	})
	handler.HandleFunc("GET /app/market-next/slug/tender-4701015/positions/", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(fixture(t, "tender-next-positions.html"))
	})

	return handler
}

func TestClassicCard(t *testing.T) {
	connector := newConnector(t, cardHandler(t, true))
	cardURL := connector.endpoint.String() + "/market/slug/tender-4700941/#btid=2"
	key := entities.ProcurementKey{Source: ID, ExternalID: "4700941"}
	card, err := connector.Card(t.Context(), source.CardQuery{Key: key, CardURL: cardURL})
	require.NoError(t, err)

	record := card.Record
	require.False(t, card.Partial)
	require.Len(t, card.Raw, 2)
	require.Equal(t, key, record.Key)
	require.Equal(t, "4700941", record.Number)
	require.Equal(t, "Запрос предложений", record.Kind)
	require.Equal(t, `Поставка ПО (Право на использование программы для ЭВМ "Платформа nanoCAD 26")`, record.Title)
	require.Contains(t, record.Properties["description"], "Аналоги КАТЕГОРИЧЕСКИ не рассматриваем.")
	require.Equal(t, `ООО "БЭСТ ПРАЙС"`, record.Organizer.Name)
	require.Empty(t, record.Organizer.INN)
	require.Equal(t, "активно", record.OriginalStatus)
	require.Equal(t, entities.ProcurementStatusOpen, record.Status)
	require.Equal(t, "2026-11-27T14:43:00Z", record.PublishedAt.Format("2006-01-02T15:04:05Z07:00"))
	require.Equal(t, "2026-12-01T09:00:00Z", record.Deadline.Format("2006-01-02T15:04:05Z07:00"))
	require.NotNil(t, record.UpdatedAt)
	require.Nil(t, record.Price, "no price is published for this procedure")
	require.Equal(t, "RUB", record.Currency)
	require.Equal(t, "Срок поставки: до 14 к.д.", record.Properties["deliveryTerms"])
	require.False(t, record.AttachmentsComplete, "documents are hidden from guests, so absence is unknown")
	require.Empty(t, record.Files)

	require.Len(t, record.Lots, 1)
	require.Equal(t, []string{"г. Москва, ул. Щепкина, д. 33"}, record.Lots[0].DeliveryPlaces)
	require.Len(t, record.Lots[0].Items, 1)
	item := record.Lots[0].Items[0]
	require.Equal(t, "Штука", item.Unit)
	require.Equal(t, "1", *item.Quantity)
	require.Contains(t, item.Name, "nanoCAD 26")
}

func TestNextCard(t *testing.T) {
	connector := newConnector(t, cardHandler(t, false))
	key := entities.ProcurementKey{Source: ID, ExternalID: "4701015"}
	card, err := connector.Card(t.Context(), source.CardQuery{
		Key: key, CardURL: connector.endpoint.String() + "/app/market-next/slug/tender-4701015/",
	})
	require.NoError(t, err)

	record := card.Record
	require.Equal(t, "Выбор поставщика лицензий, услуг технической поддержки, поверки оборудования для Х5", record.Title)
	require.Equal(t, `ПАО "КОРПОРАТИВНЫЙ ЦЕНТР ИКС 5"`, record.Organizer.Name)
	require.Equal(t, "Приём заявок", record.OriginalStatus)
	require.Equal(t, entities.ProcurementStatusOpen, record.Status)
	require.Equal(t, "2026-11-27T14:21:00Z", record.PublishedAt.Format("2006-01-02T15:04:05Z07:00"))
	require.Equal(t, "2026-12-04T13:00:00Z", record.Deadline.Format("2006-01-02T15:04:05Z07:00"))
	require.Nil(t, record.Price)
	require.Contains(t, record.Lots[0].DeliveryPlaces[0], "СРЕДНЯЯ КАЛИТНИКОВСКАЯ")
	require.Len(t, record.Lots[0].Items, 7)
	require.Equal(t, "5482981", record.Lots[0].Items[0].ID)
	require.Equal(t, "2", *record.Lots[0].Items[4].Quantity)
	require.Equal(t, "Услуга", record.Lots[0].Items[5].Unit)
	require.NotContains(t, record.Properties, "positionsTotal")
}

func TestCardRejectsOtherProcedureAndForeignURL(t *testing.T) {
	connector := newConnector(t, cardHandler(t, true))
	base := connector.endpoint.String()
	key := entities.ProcurementKey{Source: ID, ExternalID: "4700941"}

	_, err := connector.Card(t.Context(), source.CardQuery{Key: key})
	require.Error(t, err)
	_, err = connector.Card(t.Context(), source.CardQuery{Key: key, CardURL: "https://example.org/market/slug/tender-4700941/"})
	require.Error(t, err)
	other := entities.ProcurementKey{Source: ID, ExternalID: "1"}
	_, err = connector.Card(t.Context(), source.CardQuery{Key: other, CardURL: base + "/market/slug/tender-4700941/"})
	require.Error(t, err)
}

func TestStatusAndAmounts(t *testing.T) {
	require.Equal(t, entities.ProcurementStatusOpen, normalizeStatus("ПРИЁМ ЗАЯВОК"))
	require.Equal(t, entities.ProcurementStatusClosed, normalizeStatus("Завершена"))
	require.Equal(t, entities.ProcurementStatusClosed, normalizeStatus("Рассмотрение"))
	require.Equal(t, entities.ProcurementStatusOpen, normalizeStatus("Приём заявок"))
	require.Equal(t, entities.ProcurementStatusUnknown, normalizeStatus("что-то новое"))
	require.Equal(t, entities.ProcurementStatusUnknown, normalizeStatus(""))

	require.Equal(t, "493314.32", parseAmount("493 314,32 ₽"))
	require.Empty(t, parseAmount("Без указания цены"))
	require.Empty(t, parseAmount("Не указана, ₽"))
}

func TestAttachmentNotAvailablePublicly(t *testing.T) {
	_, err := New(http.DefaultClient, &url.URL{Scheme: "https", Host: "example.org"}).Attachment(
		t.Context(), source.AttachmentRequest{},
	)
	require.ErrorIs(t, err, source.ErrAttachmentURLUnavailable)
	require.ErrorContains(t, err, "not available publicly")
}

func TestNextCardRecordsIncompletePositions(t *testing.T) {
	handler := http.NewServeMux()
	handler.HandleFunc("GET /app/market-next/slug/tender-4701015/", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(fixture(t, "tender-next.html"))
	})
	handler.HandleFunc("GET /app/market-next/slug/tender-4701015/positions/", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(strings.Replace(string(fixture(t, "tender-next-positions.html")), "Всего: 7 из 7", "Всего: 7 из 12", 1)))
	})
	connector := newConnector(t, handler)
	card, err := connector.Card(t.Context(), source.CardQuery{
		Key:     entities.ProcurementKey{Source: ID, ExternalID: "4701015"},
		CardURL: connector.endpoint.String() + "/app/market-next/slug/tender-4701015/",
	})
	require.NoError(t, err)
	require.False(t, card.Partial)
	require.False(t, card.Record.AttachmentsComplete)
	require.Equal(t, "12", card.Record.Properties["positionsTotal"])
	require.Equal(t, "7", card.Record.Properties["positionsRead"])
}
