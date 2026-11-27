package clickmarket

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source"
)

func TestClickCardAndAttachments(t *testing.T) {
	handler := http.NewServeMux()
	handler.HandleFunc("POST /search", func(w http.ResponseWriter, r *http.Request) {
		var body searchRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.OrderBy["publishedAt"] != "DESC" {
			http.Error(w, "invalid publication sorting", http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`[{"id":"fixture-id","number":3724,"name":"Dr.Web","status":"OPEN"}]`))
	})
	handler.HandleFunc("GET /fixture-id", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"id":"fixture-id","number":3724,"name":"Dr.Web","status":"OPEN",
			"totalPriceWithNds":"17300.01","requirements":{"smallBusiness":true,"startMaxPriceOfContract":true},"attachmentsCount":1,
			"quoteRequestItemsCount":1}`))
	})
	handler.HandleFunc("GET /fixture-id/items", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[{"id":"item1","name":"License","quantity":"1.250","okpd2":{"code":"58.29.50.000"}}]`))
	})
	handler.HandleFunc("GET /fixture-id/attachments", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(
			[]byte(`[{"id":"attachment1","originalName":"requirements.pdf","url":"https://example.org/spec"}]`),
		)
	})
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	endpoint, err := url.Parse(server.URL)
	require.NoError(t, err)

	connector := New(server.Client(), endpoint)
	list, err := connector.List(t.Context(), source.ListQuery{Mode: entities.ProcurementPollBootstrap})
	require.NoError(t, err)
	require.True(t, list.End)
	require.Len(t, list.Observations, 1)
	require.Equal(t, "3724", list.Observations[0].Number)

	card, err := connector.Card(t.Context(), source.CardQuery{Key: list.Observations[0].Key})
	require.NoError(t, err)
	require.NotNil(t, card.Record.Price)
	require.Equal(t, "17300.01", *card.Record.Price)
	require.NotNil(t, card.Record.InitialPrice)
	require.Equal(t, "17300.01", *card.Record.InitialPrice)
	require.True(t, *card.Record.SmallFirms)
	require.Equal(t, "58.29.50.000", card.Record.Lots[0].Items[0].OKPD2)
	require.Equal(t, "1.250", *card.Record.Lots[0].Items[0].Quantity)
	require.Equal(t, "requirements.pdf", card.Record.Files[0].Name)
	require.Len(t, card.Raw, 3)
}

func TestClickOnlyMapsConfirmedStartMaximumPrice(t *testing.T) {
	endpoint, err := url.Parse(DefaultURL)
	require.NoError(t, err)

	price := "100000.00"
	card := New(http.DefaultClient, endpoint).record(requestRecord{
		ID: "fixture-id", Number: "3724", TotalPrice: &price,
	}, nil, nil)
	require.Equal(t, price, *card.Price)
	require.Nil(t, card.InitialPrice)
}

func TestClosedForSubmissions(t *testing.T) {
	endpoint, err := url.Parse(DefaultURL)
	require.NoError(t, err)
	connector := New(http.DefaultClient, endpoint)
	for _, status := range []string{"review", "archive", "archived"} {
		t.Run(status, func(t *testing.T) {
			record := connector.summary(requestRecord{Status: status})
			require.Equal(t, entities.ProcurementStatusClosed, record.Status)
			require.Equal(t, status, record.OriginalStatus)
		})
	}
}

func TestPostSubmissionStatusUsesSubmissionDeadline(t *testing.T) {
	endpoint, err := url.Parse(DefaultURL)
	require.NoError(t, err)
	connector := New(http.DefaultClient, endpoint)
	now := time.Now().UTC()
	tests := []struct {
		name     string
		deadline string
		want     entities.ProcurementStatus
	}{
		{
			name:     "expired",
			deadline: now.Add(-24 * time.Hour).Format(time.RFC3339),
			want:     entities.ProcurementStatusClosed,
		},
		{
			name:     "future",
			deadline: now.Add(24 * time.Hour).Format(time.RFC3339),
			want:     entities.ProcurementStatusUnknown,
		},
		{
			name: "missing",
			want: entities.ProcurementStatusUnknown,
		},
	}
	for _, status := range []string{"checkout", "auction"} {
		for _, tt := range tests {
			t.Run(status+"/"+tt.name, func(t *testing.T) {
				record := connector.summary(requestRecord{Status: status, Deadline: tt.deadline})
				require.Equal(t, tt.want, record.Status)
				require.Equal(t, status, record.OriginalStatus)
			})
		}
	}
}

func TestClickPartialCardRetainsKnownDetails(t *testing.T) {
	handler := http.NewServeMux()
	handler.HandleFunc("GET /fixture-id", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"id":"fixture-id","number":3724,"name":"Dr.Web","status":"OPEN","attachmentsCount":2}`))
	})
	handler.HandleFunc("GET /fixture-id/items", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[]`))
	})
	handler.HandleFunc("GET /fixture-id/attachments", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[{"id":"f","originalName":"requirements.pdf","url":"https://example.org/spec"}]`))
	})
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	endpoint, err := url.Parse(server.URL)
	require.NoError(t, err)
	connector := New(server.Client(), endpoint)
	key := entities.ProcurementKey{Source: ID, ExternalID: "fixture-id"}
	card, err := connector.Card(t.Context(), source.CardQuery{Key: key})
	require.NoError(t, err)
	require.True(t, card.Partial)
	require.Equal(t, key, card.Record.Key)
	require.Equal(t, "Dr.Web", card.Record.Title)
	require.False(t, card.Record.AttachmentsComplete)
	require.Len(t, card.Record.Files, 1)
}
