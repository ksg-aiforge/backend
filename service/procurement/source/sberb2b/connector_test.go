package sberb2b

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

func TestSberMissingPrice(t *testing.T) {
	handler := http.NewServeMux()
	handler.HandleFunc("POST /request/get-public-requests", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			OrderBy  map[string]string            `json:"orderBy"`
			SelectBy map[string]map[string]string `json:"selectBy"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil ||
			r.URL.Query().Get("r_published_at") != "desc" || body.OrderBy["r_published_at"] != "desc" ||
			body.SelectBy["where"]["r_public_request_status"] != "receiving_kp" ||
			body.SelectBy["where"]["published_at"] != "2026-10-26T03:00:00+03:00" {

			http.Error(w, "invalid publication and status filters", http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`{"success":true,"data":{"list":[{"number":56351262,
			"name":"Test license","public_request_status":"receiving_kp","without_start_price":true}],"total":1}}`))
	})
	handler.HandleFunc("GET /needs/56351262", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<need-for-public-page :need="{&quot;number&quot;:56351262,
			&quot;name&quot;:&quot;Test license&quot;,&quot;without_start_price&quot;:true,
			&quot;need_condition&quot;:{&quot;total_price&quot;:0}}"></need-for-public-page>`))
	})
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	endpoint, err := url.Parse(server.URL)
	require.NoError(t, err)

	connector := New(server.Client(), endpoint)
	list, err := connector.List(t.Context(), source.ListQuery{
		PublishedSince: time.Date(2026, 10, 26, 0, 0, 0, 0, time.UTC),
	})
	require.NoError(t, err)
	require.Len(t, list.Observations, 1)
	require.Equal(t, "56351262", list.Observations[0].Number)

	card, err := connector.Card(t.Context(), source.CardQuery{Key: list.Observations[0].Key})
	require.NoError(t, err)
	require.Equal(t, "Test license", card.Record.Title)
	require.Nil(t, card.Record.Price)
	require.Nil(t, card.Record.InitialPrice)
	require.Equal(t, "без НМЦ", card.Record.Properties["нмц"])
}

func TestSberMapsStartPriceToInitialPrice(t *testing.T) {
	handler := http.NewServeMux()
	handler.HandleFunc("GET /needs/56351263", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<need-for-public-page :need="{&quot;number&quot;:56351263,
			&quot;name&quot;:&quot;Test license&quot;,&quot;without_start_price&quot;:false,
			&quot;need_condition&quot;:{&quot;total_price&quot;:491167.50}}"></need-for-public-page>`))
	})
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	endpoint, err := url.Parse(server.URL)
	require.NoError(t, err)

	card, err := New(server.Client(), endpoint).Card(t.Context(), source.CardQuery{
		Key: entities.ProcurementKey{Source: ID, ExternalID: "56351263"},
	})
	require.NoError(t, err)
	require.NotNil(t, card.Record.Price)
	require.Equal(t, "491167.50", *card.Record.Price)
	require.NotNil(t, card.Record.InitialPrice)
	require.Equal(t, "491167.50", *card.Record.InitialPrice)
}

func TestSberDoesNotConfirmStartPriceWhenFlagIsMissing(t *testing.T) {
	handler := http.NewServeMux()
	handler.HandleFunc("GET /needs/56351264", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<need-for-public-page :need="{&quot;number&quot;:56351264,
			&quot;name&quot;:&quot;Test license&quot;,&quot;need_condition&quot;:{&quot;total_price&quot;:491167.50}}"></need-for-public-page>`))
	})
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	endpoint, err := url.Parse(server.URL)
	require.NoError(t, err)

	card, err := New(server.Client(), endpoint).Card(t.Context(), source.CardQuery{
		Key: entities.ProcurementKey{Source: ID, ExternalID: "56351264"},
	})
	require.NoError(t, err)
	require.NotNil(t, card.Record.Price)
	require.Equal(t, "491167.50", *card.Record.Price)
	require.Nil(t, card.Record.InitialPrice)
	require.Empty(t, card.Record.Properties["нмц"])
}

func TestSberSupportsCurrentAndLegacyAttachmentFields(t *testing.T) {
	handler := http.NewServeMux()
	handler.HandleFunc("GET /needs/56351265", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<need-for-public-page :need="{&quot;number&quot;:56351265,
			&quot;name&quot;:&quot;Test license&quot;,&quot;without_start_price&quot;:true,
			&quot;need_condition&quot;:{&quot;attachments_files&quot;:[
				{&quot;id&quot;:&quot;current&quot;,&quot;original_name&quot;:&quot;Specification.docx&quot;,&quot;web_path&quot;:&quot;/public/current&quot;},
				{&quot;id&quot;:&quot;legacy&quot;,&quot;name&quot;:&quot;Legacy.pdf&quot;,&quot;url&quot;:&quot;/public/legacy&quot;}
			]}}"></need-for-public-page>`))
	})
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	endpoint, err := url.Parse(server.URL)
	require.NoError(t, err)

	card, err := New(server.Client(), endpoint).Card(t.Context(), source.CardQuery{
		Key: entities.ProcurementKey{Source: ID, ExternalID: "56351265"},
	})
	require.NoError(t, err)
	require.Equal(t, []entities.ProcurementFile{
		{ID: "current", Name: "Specification.docx", URL: server.URL + "/public/current"},
		{ID: "legacy", Name: "Legacy.pdf", URL: server.URL + "/public/legacy"},
	}, card.Record.Files)
}

func TestSberKeepsCategories(t *testing.T) {
	handler := http.NewServeMux()
	handler.HandleFunc("GET /needs/27444124", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<need-for-public-page :need="{&quot;number&quot;:27444124,
			&quot;name&quot;:&quot;Test lamps&quot;,&quot;without_start_price&quot;:true,
			&quot;categories&quot;:[{&quot;name&quot;:&quot;Фонарь ручной&quot;,&quot;id&quot;:&quot;fe261bf9-3ef6-472d-9097-b8729f76e832&quot;},
			{&quot;name&quot;:&quot;Батарейки&quot;,&quot;id&quot;:&quot;aa&quot;}],
			&quot;need_condition&quot;:{&quot;total_price&quot;:0}}"></need-for-public-page>`))
	})
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	endpoint, err := url.Parse(server.URL)
	require.NoError(t, err)

	card, err := New(server.Client(), endpoint).Card(t.Context(), source.CardQuery{
		Key: entities.ProcurementKey{Source: ID, ExternalID: "27444124"},
	})
	require.NoError(t, err)
	require.Equal(t, "Фонарь ручной; Батарейки", card.Record.Properties["categories"])
}

func TestSberOmitsEmptyCategories(t *testing.T) {
	handler := http.NewServeMux()
	handler.HandleFunc("GET /needs/1", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<need-for-public-page :need="{&quot;number&quot;:1,&quot;name&quot;:&quot;T&quot;,
			&quot;categories&quot;:[],&quot;need_condition&quot;:{}}"></need-for-public-page>`))
	})
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	endpoint, err := url.Parse(server.URL)
	require.NoError(t, err)

	card, err := New(server.Client(), endpoint).Card(t.Context(), source.CardQuery{
		Key: entities.ProcurementKey{Source: ID, ExternalID: "1"},
	})
	require.NoError(t, err)
	require.NotContains(t, card.Record.Properties, "categories")
}

func TestSberToleratesUnusualCategories(t *testing.T) {
	cases := map[string]string{
		`[{&quot;name&quot;:&quot;A;B&quot;},{&quot;name&quot;:&quot;C&quot;}]`:                                  "A\\;B; C",
		`[{&quot;name&quot;:&quot;A&quot;},{&quot;name&quot;:&quot;A&quot;},{&quot;name&quot;:&quot; B &quot;}]`: "A; B",
		`[&quot;A&quot;,{&quot;name&quot;:&quot;B&quot;},7,null,{&quot;name&quot;:5}]`:                           "A; B",
		`{&quot;name&quot;:&quot;A&quot;}`:                                                                       "",
		`&quot;A&quot;`:                                                                                          "",
		`null`:                                                                                                   "",
	}
	for categories, want := range cases {
		handler := http.NewServeMux()
		handler.HandleFunc("GET /needs/9", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`<need-for-public-page :need="{&quot;number&quot;:9,&quot;name&quot;:&quot;T&quot;,` +
				`&quot;categories&quot;:` + categories + `,&quot;need_condition&quot;:{}}"></need-for-public-page>`))
		})
		server := httptest.NewServer(handler)
		endpoint, err := url.Parse(server.URL)
		require.NoError(t, err)

		card, err := New(server.Client(), endpoint).Card(t.Context(), source.CardQuery{
			Key: entities.ProcurementKey{Source: ID, ExternalID: "9"},
		})
		server.Close()
		require.NoError(t, err, categories)
		require.Equal(t, "T", card.Record.Title)
		if want == "" {
			require.NotContains(t, card.Record.Properties, "categories", categories)
		} else {
			require.Equal(t, want, card.Record.Properties["categories"], categories)
		}
	}
}
