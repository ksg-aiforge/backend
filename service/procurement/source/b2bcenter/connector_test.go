package b2bcenter

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/qualification"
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
		page, err := connector.List(
			t.Context(),
			source.ListQuery{Mode: entities.ProcurementPollIncremental, Cursor: cursor},
		)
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
	require.Equal(t, searchQueries(), queries)
	require.False(t, connector.Capabilities().StableCursor)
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
	require.Empty(t, first.Title)
	require.Contains(t, string(page.Raw[:min(2000, len(page.Raw))]), "Выбор поставщика <mark>лицензий")
	require.Equal(t, `ПАО "КОРПОРАТИВНЫЙ ЦЕНТР ИКС 5"`, first.CustomerName)
	require.Equal(
		t,
		connector.endpoint.String()+"/app/market-next/vybor-postavshchika-litsenzii-uslug-tekhnicheskoi-podderzhki-poverki/tender-4701015/",
		first.CardURL,
	)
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

func TestListLeavesFutureDeadlineUnconfirmedUntilCard(t *testing.T) {
	now := time.Now()
	body := fmt.Sprintf(`{"trades":[{
		"trade_id":7,"url":"/market/a/tender-7/",
		"date_published":%q,"date_actual":%q}]}`,
		now.Add(-24*time.Hour).Format("02.01.2006 15:04"),
		now.Add(24*time.Hour).Format("02.01.2006 15:04"),
	)
	connector := listServer(t, map[string]string{"": body}, nil)

	page, err := connector.List(t.Context(), source.ListQuery{})
	require.NoError(t, err)
	require.Len(t, page.Observations, 1)
	record := page.Observations[0]
	require.NotNil(t, record.Deadline)
	require.Equal(t, entities.ProcurementStatusUnknown, record.Status)
	require.Equal(t, entities.ProcurementStatusAwaitingOpen, record.StatusForImport(now))
}

func TestListRecognizesMarketResearchAndRublePrice(t *testing.T) {
	connector := listServer(t, map[string]string{"": `{"trades":[
		{"trade_id":57979,"description":"Исследование рынка","url":"/market/it/tenders-57979/",
		 "date_published":"27.11.2026 10:00","price":"Без указания цены"},
		{"trade_id":4697339,"description":"Лицензии","url":"/market/it/tender-4697339/",
		 "date_published":"27.11.2026 10:00","price":"493 314,32&nbsp;<span>₽</span>"},
		{"trade_id":10,"description":"Другая валюта","url":"/market/it/tender-10/",
		 "date_published":"27.11.2026 10:00","price":"250 000 €"}]}`}, nil)
	page, err := connector.List(t.Context(), source.ListQuery{})
	require.NoError(t, err)
	require.Len(t, page.Observations, 3)
	require.Equal(t, "57979", page.Observations[0].Key.ExternalID)
	require.Nil(t, page.Observations[0].InitialPrice)
	require.Equal(t, "493314.32", *page.Observations[1].InitialPrice)
	require.Nil(t, page.Observations[2].InitialPrice)
}

func TestCardAcceptsClassicDescriptionWithoutFullClass(t *testing.T) {
	base := string(fixture(t, "tender-classic.html"))
	base = strings.ReplaceAll(base, "expandable-text full", "expandable-text")
	connector := newConnector(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("action") == positionsAction {
			_, _ = w.Write(fixture(t, "tender-classic-positions.html"))
			return
		}
		_, _ = w.Write([]byte(base))
	}))
	key := entities.ProcurementKey{Source: ID, ExternalID: "4700941"}
	card, err := connector.Card(t.Context(), source.CardQuery{
		Key: key, CardURL: connector.endpoint.String() + "/market/slug/tender-4700941/",
	})
	require.NoError(t, err)
	require.Contains(t, card.Record.Title, "Поставка ПО")
}

func TestCardUsesConfirmedDetailPriceForQualification(t *testing.T) {
	handler := http.NewServeMux()
	handler.HandleFunc("/market/slug/tender-4700941/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("action") == positionsAction {
			_, _ = w.Write(fixture(t, "tender-classic-positions.html"))
			return
		}
		body := string(fixture(t, "tender-classic.html"))
		extra := `<tr><td class="fname">Общая стоимость закупки:</td><td>1 200 000 ₽</td></tr>`
		_, _ = w.Write([]byte(strings.Replace(body, "</table>", extra+"</table>", 1)))
	})
	connector := newConnector(t, handler)
	amount := "493314.32"
	card, err := connector.Card(t.Context(), source.CardQuery{
		Key:     entities.ProcurementKey{Source: ID, ExternalID: "4700941"},
		CardURL: connector.endpoint.String() + "/market/slug/tender-4700941/",
		Summary: entities.ProcurementSummary{InitialPrice: &amount},
	})
	require.NoError(t, err)
	require.Equal(t, "1200000", *card.Record.InitialPrice)
	require.Equal(t, "1200000", *card.Record.Lots[0].Price)
	facts := qualification.CheckCard(card.Record, time.Time{})
	for _, check := range facts.Conditions {
		if check.Code == entities.QualificationNMC {
			require.Equal(t, entities.QualificationNo, check.Verdict)
			return
		}
	}
	t.Fatal("missing NMC condition")
}

func TestCardDoesNotUseListRublePriceWhenDetailDeclaresAnotherValue(t *testing.T) {
	for _, price := range []string{"Без указания цены", "2 500 EUR"} {
		t.Run(price, func(t *testing.T) {
			handler := cardHandler(t, false)
			connector := newConnector(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/positions/") {
					handler.ServeHTTP(w, r)
					return
				}
				body := string(fixture(t, "tender-next.html"))
				body = strings.Replace(body, "Не указана, &#x20BD;", price, 1)
				_, _ = w.Write([]byte(body))
			}))
			listPrice := "493314.32"
			record, err := connector.Card(t.Context(), source.CardQuery{
				Key:     entities.ProcurementKey{Source: ID, ExternalID: "4701015"},
				CardURL: connector.endpoint.String() + "/app/market-next/slug/tender-4701015/",
				Summary: entities.ProcurementSummary{InitialPrice: &listPrice},
			})
			require.NoError(t, err)
			require.Nil(t, record.Record.InitialPrice)
			require.Nil(t, record.Record.Price)
			require.Nil(t, record.Record.Lots[0].Price)
			require.Equal(t, price, record.Record.Properties["publishedPrice"])
		})
	}
}

func TestListEmptyAndInvalidBodies(t *testing.T) {
	connector := listServer(t, map[string]string{
		"": `{"trades":[]}`, searchQueries()[1]: `{"trades":null}`, searchQueries()[2]: `not json`,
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
	for _, text := range searchQueries() {
		bodies[text] = `{"trades":[]}`
	}
	connector := listServer(t, bodies, nil)

	page, err := connector.List(t.Context(), source.ListQuery{Cursor: "5"})
	require.NoError(t, err)
	require.Equal(t, "6", page.NextCursor)

	last, err := connector.List(t.Context(), source.ListQuery{Cursor: strconv.Itoa(len(searchQueries()))})
	require.NoError(t, err)
	require.True(t, last.End)
	require.Empty(t, last.NextCursor)

	for _, cursor := range []string{"x", "0", "-1", strconv.Itoa(len(searchQueries()) + 1), "999"} {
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
	require.Empty(t, searchQueries()[0])
}

func TestListTakesMissingPublicationDateFromCard(t *testing.T) {
	connector := listServer(t, map[string]string{"": `{"trades":[
		{"trade_id":4700941,"description":"dated by card","url":"/market/slug/tender-4700941/"},
		{"trade_id":5,"description":"gone","url":"/market/gone/tender-5/"}]}`},
		func(mux *http.ServeMux) {
			mux.HandleFunc("/market/slug/", func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Has("action") {
					http.Error(w, "positions unavailable", http.StatusServiceUnavailable)
					return
				}
				_, _ = w.Write(fixture(t, "tender-classic.html"))
			})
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
			if r.URL.Query().Get("action") == positionsAction {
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
	handler.HandleFunc(
		"GET /app/market-next/slug/tender-4701015/positions/",
		func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write(fixture(t, "tender-next-positions.html"))
		},
	)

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
	require.Equal(
		t,
		"Выбор поставщика лицензий, услуг технической поддержки, поверки оборудования для Х5",
		record.Title,
	)
	require.Equal(t, `ПАО "КОРПОРАТИВНЫЙ ЦЕНТР ИКС 5"`, record.Organizer.Name)
	require.Equal(t, "Приём заявок", record.OriginalStatus)
	require.Equal(t, entities.ProcurementStatusOpen, record.Status)
	require.Equal(t, "2026-11-27T14:21:00Z", record.PublishedAt.Format("2006-01-02T15:04:05Z07:00"))
	require.Equal(t, "2026-12-04T13:00:00Z", record.Deadline.Format("2006-01-02T15:04:05Z07:00"))
	require.Nil(t, record.Price)
	require.Contains(t, record.Lots[0].DeliveryPlaces[0], "СРЕДНЯЯ КАЛИТНИКОВСКАЯ")
	require.Contains(t, record.Properties["paymentTerms"], "Цены фиксируются")
	require.Contains(t, record.Properties["deliveryTerms"], "в электронном виде")
	require.Contains(t, record.Properties["okpdCategories"], "26")
	require.Len(t, record.Lots[0].Items, 7)
	require.Equal(t, "5482981", record.Lots[0].Items[0].ID)
	require.Equal(t, "2", *record.Lots[0].Items[4].Quantity)
	require.Equal(t, "Услуга", record.Lots[0].Items[5].Unit)
	require.NotContains(t, record.Properties, "positionsTotal")
}

func TestMarketResearchCardUsesPublishedDateAndDistinctLots(t *testing.T) {
	connector := newConnector(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" {
			http.Error(w, "unexpected positions request", http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`<div class="h3 h1" itemprop="headline">Исследование рынка № 57979
			<div class="s2">Сопровождение ИТ</div></div>
			<table><tr><td class="fname">Исследование объявлено:</td><td>27.11.2026 15:28</td></tr>
			<tr><td class="fname">Описание:</td><td><span itemprop="articleBody"><h1>Сопровождение ИТ</h1>
			<h2><b>Лот № 1.</b> Сопровождение</h2><h2><b>Лот № 2.</b> Лицензии</h2></span></td></tr></table>`))
	}))
	card, err := connector.Card(t.Context(), source.CardQuery{
		Key:     entities.ProcurementKey{Source: ID, ExternalID: "57979"},
		CardURL: connector.endpoint.String() + "/market/it/tenders-57979/",
	})
	require.NoError(t, err)
	require.Equal(t, "Исследование рынка", card.Record.Kind)
	require.Equal(t, "Сопровождение ИТ", card.Record.Title)
	require.Equal(t, "2026-11-27T12:28:00Z", card.Record.PublishedAt.Format(time.RFC3339))
	require.Len(t, card.Record.Lots, 2)
	require.Equal(t, "1", card.Record.Lots[0].ID)
	require.Equal(t, "Сопровождение", card.Record.Lots[0].Subject)
	require.Equal(t, "2", card.Record.Lots[1].ID)
	require.Equal(t, "Лицензии", card.Record.Lots[1].Subject)
	require.False(t, card.Record.AttachmentsComplete)
}

func TestClassicPositionsUseColumnTitles(t *testing.T) {
	root, err := source.ParseHTML([]byte(`<table id="positions-table">
		<tr class="thead"><td>№</td><td>Наименование</td><td>ЕНС</td><td>Завод</td>
		<td>Количество</td><td>Единицы измерения</td></tr>
		<tr><td>1</td><td>Первая позиция</td><td>123456</td><td>—</td><td>1</td><td>шт.</td></tr>
		<tr><td>2</td><td>Вторая позиция</td><td>123457</td><td>—</td><td>2</td><td>шт.</td></tr>
		</table>`))
	require.NoError(t, err)
	items := parsePositionsClassic(root)
	require.Len(t, items, 2)
	require.Equal(t, "1", *items[0].Quantity)
	require.Equal(t, "2", *items[1].Quantity)
	require.Equal(t, "шт.", items[0].Unit)
}

func TestCardRejectsOtherProcedureAndForeignURL(t *testing.T) {
	connector := newConnector(t, cardHandler(t, true))
	base := connector.endpoint.String()
	key := entities.ProcurementKey{Source: ID, ExternalID: "4700941"}

	_, err := connector.Card(t.Context(), source.CardQuery{Key: key})
	require.Error(t, err)
	_, err = connector.Card(
		t.Context(),
		source.CardQuery{Key: key, CardURL: "https://example.org/market/slug/tender-4700941/"},
	)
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

func TestNextCardReadsAllPositionsWithDeclaredScale(t *testing.T) {
	connector := nextPositionsConnector(t, "")
	card, err := connector.Card(t.Context(), source.CardQuery{
		Key:     entities.ProcurementKey{Source: ID, ExternalID: "4700770"},
		CardURL: connector.endpoint.String() + "/app/market-next/slug/tender-4700770/",
	})
	require.NoError(t, err)
	items := card.Record.Lots[0].Items
	require.Len(t, items, 33)
	require.Equal(t, "5483108", items[0].ID)
	require.Equal(t, "2", *items[0].Quantity)
	require.Equal(t, "1.25", *items[10].Quantity)
	require.Equal(t, "5483140", items[32].ID)
	require.Equal(t, "Штука", items[32].Unit)
	require.False(t, card.Record.AttachmentsComplete)
}

func TestNextCardRejectsIncompletePositionPages(t *testing.T) {
	for _, mode := range []string{"http error", "provider error", "repeat", "empty", "changed count", "absent count"} {
		t.Run(mode, func(t *testing.T) {
			connector := nextPositionsConnector(t, mode)
			card, err := connector.Card(t.Context(), source.CardQuery{
				Key:     entities.ProcurementKey{Source: ID, ExternalID: "4700770"},
				CardURL: connector.endpoint.String() + "/app/market-next/slug/tender-4700770/",
			})
			require.Error(t, err)
			require.Empty(t, card.Record.Key)
		})
	}
}

func nextPositionsConnector(t *testing.T, mode string) *Connector {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /app/market-next/slug/tender-4700770/", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<div class="trade-header-title">Инструмент</div><b data-xid="trade-id">№ 4700770</b>`))
	})
	mux.HandleFunc("GET /app/market-next/slug/tender-4700770/positions/", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("<table>"))
		for i := range 10 {
			_, _ = fmt.Fprintf(w, `<tr data-row-key="position:%d"><td data-xid="subject">Инструмент %d</td>
                <td data-xid="quantity">2</td><td data-xid="units">Штука</td></tr>`, 5483108+i, i)
		}
		_, _ = w.Write([]byte("</table><div>Всего: 10 из 33</div>"))
	})
	mux.HandleFunc(
		"POST /market/openapi/positions/get_position_fields_template",
		func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"status":{"code":1},"position_fields_template":{
			"trade_id":{"value":4700770},"fields":{"fields":[{"sys_name":"quantity","additional_data":{"scale":3}}]}}}`))
		},
	)
	mux.HandleFunc(
		"POST /market/openapi/positions/get_positions_aggregates_list",
		func(w http.ResponseWriter, r *http.Request) {
			var input struct {
				TradeID struct {
					Value int64 `json:"value"`
				} `json:"trade_id"`
				Offset int `json:"offset"`
				Limit  int `json:"limit"`
			}
			if json.NewDecoder(r.Body).Decode(&input) != nil || input.TradeID.Value != 4700770 ||
				input.Limit < 1 || input.Offset < 0 || input.Offset > 33 {

				http.Error(w, "unexpected positions request", http.StatusBadRequest)
				return
			}
			total := 33
			count := fmt.Sprintf(`,"count":%d`, total)
			size := min(total-input.Offset, input.Limit)
			start := input.Offset
			if input.Offset > 0 {
				switch mode {
				case "http error":
					http.Error(w, "temporarily unavailable", http.StatusServiceUnavailable)
					return
				case "provider error":
					_, _ = w.Write([]byte(`{"status":{"code":0,"message":"access denied"}}`))
					return
				case "repeat":
					start = 0
				case "empty":
					size = 0
				case "changed count":
					count = `,"count":34`
				case "absent count":
					count = ""
				}
			}
			parts := make([]string, 0, size)
			for j := range size {
				i := start + j
				amount := 2000
				if i == 10 {
					amount = 1250
				}
				parts = append(parts, fmt.Sprintf(`{"position":{"id":{"value":%d},"fields_values":{"fields_values":[
				{"field_sys_name":"subject","string_value":"Инструмент %d"},
				{"field_sys_name":"units","string_value":"Штука"},
				{"field_sys_name":"quantity","decimal_value":%d}]}}}`, 5483108+i, i, amount))
			}
			_, _ = fmt.Fprintf(w, `{"status":{"code":1},"positions_aggregates_list":{"positions_aggregates":[%s]%s}}`,
				strings.Join(parts, ","), count)
		},
	)
	return newConnector(t, mux)
}

func TestSearchDescriptionsDoNotChangeTheObservedSummary(t *testing.T) {
	head := `{"trades":[{"trade_id":4700941,"date_published":"27.11.2026 10:00",
		"url":"/market/it/tender-4700941/","description":"Поставка ПО\nДоставка включена"}]}`
	relevance := `{"trades":[{"trade_id":4700941,"date_published":"27.11.2026 10:00",
		"url":"/market/it/tender-4700941/","description":"Поставка <mark>ПО</mark> Доставка включена"}]}`
	connector := listServer(t, map[string]string{"": head, searchQueries()[1]: relevance}, nil)
	first, err := connector.List(t.Context(), source.ListQuery{})
	require.NoError(t, err)
	second, err := connector.List(t.Context(), source.ListQuery{Cursor: first.NextCursor})
	require.NoError(t, err)
	require.Equal(t, first.Observations, second.Observations)
	require.NotEqual(t, first.Raw, second.Raw)
}

func TestClassicNoticeWithoutPublicPositionsKeepsPriceAndTitle(t *testing.T) {
	connector := newConnector(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Has("action") {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`<h1>Запрос предложений № 4697339</h1>
			<div class="nav-pills"><ul><li class="active"><span>Извещение</span></li>
			<li><a href="?action=explanation">Разъяснения - 0</a></li></ul></div>
			<div class="expandable-text"><span itemprop="articleBody">Право использования ПО</span></div>`))
	}))
	key := entities.ProcurementKey{Source: ID, ExternalID: "4697339"}
	amount := "493314.32"
	card, err := connector.Card(t.Context(), source.CardQuery{
		Key: key, CardURL: connector.endpoint.String() + "/market/it/tender-4697339/",
		Summary: entities.ProcurementSummary{InitialPrice: &amount},
	})
	require.NoError(t, err)
	require.Equal(t, "Право использования ПО", card.Record.Title)
	require.Equal(t, "493314.32", *card.Record.Price)
	require.Empty(t, card.Record.Lots)
	require.Equal(t, "not_listed", card.Record.Properties["publicPositions"])
}

func TestNextCardKeepsPositionUnderItsOfficialLot(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /app/market-next/it/tender-4693556/", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<div class="trade-header-title">Лицензии</div><b data-xid="trade-id">№ 4693556</b>
			<div data-xid="total-positions-price-text">404 356,00 ₽</div>`))
	})
	mux.HandleFunc("GET /app/market-next/it/tender-4693556/positions/", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<table><tr data-row-key="lot:323780"><td>Лот 1</td></tr>
			<tr data-row-key="position:323780:5398534"><td data-xid="subject">Лицензия</td>
			<td data-xid="quantity">2</td><td data-xid="units">шт.</td></tr></table><div>Всего: 1 из 1</div>`))
	})
	mux.HandleFunc(
		"POST /market/openapi/positions/get_position_fields_template",
		func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"status":{"code":1},"position_fields_template":{
			"trade_id":{"value":4693556},"fields":{"fields":[{"sys_name":"quantity","additional_data":{"scale":3}}]}}}`))
		},
	)
	mux.HandleFunc(
		"POST /market/openapi/positions/get_positions_groups_aggregates_list",
		func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"status":{"code":1},"positions_groups_aggregates_list":{
			"count":1,"positions_count":1,"groups_aggregates":[{"position_group":{"id":{"value":323780},
			"fields_values":{"fields_values":[{"field_sys_name":"subject","string_value":"Лот ПО"},
			{"field_sys_name":"number","string_value":"1"}]}},"positions_aggregates_list":{"count":1,"positions_aggregates":[
			{"position":{"id":{"value":5398534},"fields_values":{"fields_values":[
			{"field_sys_name":"subject","string_value":"Лицензия"},{"field_sys_name":"units","string_value":"шт."},
			{"field_sys_name":"quantity","decimal_value":2000}]}}}]}}]}}`))
		},
	)
	mux.HandleFunc(
		"POST /market/openapi/positions/get_positions_aggregates_list",
		func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"status":{"code":1},"positions_aggregates_list":{"count":1,"positions_aggregates":[
			{"position":{"id":{"value":5398534},"fields_values":{"fields_values":[
			{"field_sys_name":"subject","string_value":"Лицензия"},{"field_sys_name":"units","string_value":"шт."},
			{"field_sys_name":"quantity","decimal_value":2000}]}}}]}}`))
		},
	)
	connector := newConnector(t, mux)
	card, err := connector.Card(t.Context(), source.CardQuery{
		Key:     entities.ProcurementKey{Source: ID, ExternalID: "4693556"},
		CardURL: connector.endpoint.String() + "/app/market-next/it/tender-4693556/",
	})
	require.NoError(t, err)
	require.Len(t, card.Record.Lots, 1)
	lot := card.Record.Lots[0]
	require.Equal(t, "323780", lot.ID)
	require.Equal(t, "1", lot.Number)
	require.Equal(t, "Лот ПО", lot.Subject)
	require.NotNil(t, lot.Price)
	require.Equal(t, "404356.00", *lot.Price)
	require.Len(t, lot.Items, 1)
	require.Equal(t, "5398534", lot.Items[0].ID)
	require.Equal(t, "2", *lot.Items[0].Quantity)
}
