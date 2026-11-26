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

	requests := make(chan string, 2)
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
	from := time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC)
	got, err := connector.List(t.Context(), source.ListQuery{Mode: entities.ProcurementPollIncremental, From: from})
	require.NoError(t, err)
	require.Equal(t, "2", got.NextCursor)
	require.False(t, got.End)
	require.Len(t, got.Observations, 1)
	require.Equal(t, "956493", got.Observations[0].Key.ExternalID)
	require.Equal(t, "956493", got.Observations[0].Number)
	require.Equal(t, fixture, got.Raw)
	require.Contains(t, <-requests, "<startUpdateAt>2026-11-02T10:00:00+00:00</startUpdateAt>")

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
