package tektorg

import (
	"io"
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

func TestProceduresMarket(t *testing.T) {
	fixture, err := os.ReadFile("testdata/market.xml")
	require.NoError(t, err)

	requests := make(chan string, 3)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, readErr := io.ReadAll(r.Body)
		if readErr != nil {
			http.Error(w, "bad body", http.StatusBadRequest)
			return
		}
		requests <- string(data)
		_, _ = w.Write(fixture)
	}))
	t.Cleanup(server.Close)
	endpoint, err := url.Parse(server.URL)
	require.NoError(t, err)

	connector := New(server.Client(), endpoint)
	cutoff := time.Date(2026, 10, 26, 0, 0, 0, 0, time.FixedZone("MSK", 3*60*60))
	_, err = connector.List(
		t.Context(),
		source.ListQuery{Mode: entities.ProcurementPollBootstrap, PublishedSince: cutoff},
	)
	require.NoError(t, err)
	bootstrap := <-requests
	require.Contains(t, bootstrap, "<startDate>2026-10-26T00:00:00+03:00</startDate>")
	require.Contains(t, bootstrap, "<sort><field>datePublished</field><operator>desc</operator></sort>")

	from := time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC)
	got, err := connector.List(t.Context(), source.ListQuery{
		Mode: entities.ProcurementPollIncremental, From: from, PublishedSince: cutoff,
	})
	require.NoError(t, err)
	require.Equal(t, "2", got.NextCursor)
	require.False(t, got.End)
	require.Len(t, got.Observations, 1)
	require.Equal(t, "956493", got.Observations[0].Key.ExternalID)
	require.Equal(t, "956493", got.Observations[0].Number)
	require.Equal(t, fixture, got.Raw)
	incremental := <-requests
	require.Contains(t, incremental, "<startUpdateAt>2026-11-02T10:00:00+00:00</startUpdateAt>")
	require.NotContains(t, incremental, "<startDate>")

	card, err := connector.Card(t.Context(), source.CardQuery{Key: got.Observations[0].Key})
	require.NoError(t, err)
	require.Equal(t, "956493", card.Record.Key.ExternalID)
	require.Equal(t, "2026-11-02T10:46:46Z", card.Record.PublishedAt.Format(time.RFC3339))
	require.Equal(t, "18843.36", *card.Record.Price)
	require.Equal(t, "18843.36", *card.Record.Lots[0].Price)
	require.Equal(t, "ТЗ.pdf", card.Record.Files[0].Name)
	require.Equal(t, "42", card.Record.Files[0].LotID)
	require.Contains(t, <-requests, "<registryNumber>956493</registryNumber>")
}

func TestProcedureStatusDuringCommissionReview(t *testing.T) {
	review := lot{Status: "Работа комиссии"}
	completed := procedure{Lots: []lot{review, {Status: "Архив"}}}
	status, original := completed.status()
	require.Equal(t, entities.ProcurementStatusClosed, status)
	require.Equal(t, "Работа комиссии, Архив", original)

	open := procedure{Lots: []lot{review, {Status: "Приём заявок"}}}
	status, original = open.status()
	require.Equal(t, entities.ProcurementStatusOpen, status)
	require.Equal(t, "Приём заявок", original)
}

func TestAmbiguousZeroPrice(t *testing.T) {
	fixture, err := os.ReadFile("testdata/market.xml")
	require.NoError(t, err)
	body := strings.ReplaceAll(string(fixture), "18843.36", "0")
	decoded, err := decodeResponse([]byte(body))
	require.NoError(t, err)

	card, err := decoded.Procedures[0].record()
	require.NoError(t, err)
	require.Nil(t, card.Price)
	require.Nil(t, card.Lots[0].Price)
}

func TestLotUnitsBecomeItems(t *testing.T) {
	fixture, err := os.ReadFile("testdata/market-units.xml")
	require.NoError(t, err)
	decoded, err := decodeResponse(fixture)
	require.NoError(t, err)

	card, err := decoded.Procedures[0].record()
	require.NoError(t, err)
	require.Len(t, card.Lots, 1)
	items := card.Lots[0].Items
	require.Len(t, items, 2)
	require.Equal(t, "Рукав пожарный напорный 77мм 1,6 МПа с головками ГР-80 (скатка 20м)", items[0].Name)
	require.Equal(t, "22.19.30.137", items[0].OKPD2)
	require.Equal(t, "шт", items[0].Unit)
	require.Equal(t, "964067-1", items[0].ID)
	require.Equal(t, "964067-2", items[1].ID)
	require.NotNil(t, items[0].Quantity)
	require.Equal(t, "18", *items[0].Quantity)
	require.Equal(t, "50", *items[1].Quantity)
}

func TestUnitNameByOKEI(t *testing.T) {
	require.Equal(t, "кг", unitName("166"))
	require.Equal(t, "м²", unitName("055"))
	require.Equal(t, "усл. ед.", unitName(" 876 "))
	require.Equal(t, "пог. м", unitName("018"))
	require.Equal(t, "ед.", unitName("642"))
	require.Equal(t, "тыс. шт", unitName("798"))
	require.Equal(t, "ОКЕИ 999", unitName("999"))
	require.Empty(t, unitName(""))
}
