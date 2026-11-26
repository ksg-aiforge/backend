package roseltorg

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source"
)

func TestRoseltorgProcedureAndLot(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<div id="auction_search_results" class="js-etp-procedure-grid">
			<div class="js-etp-procedure-grid-item"><a class="search-results__link--description"
			href="/procedure/B2611261053117/1">First lot</a>
			<div class="search-results__status status__icon--acceptance">Прием заявок 6 дн.</div>
			<div><p class="search-results__inline-title">Окончание приема заявок</p>
			<time class="search-results__time">02.12.2026 в 16:00</time></div></div>
			<div class="js-etp-procedure-grid-item"><a class="search-results__link--description"
				href="/procedure/B2611261053117/2">Second lot</a></div>
			<div class="js-etp-procedure-grid-item"><a class="search-results__link--description"
			href="/procedure/B2611261053117/3">Third lot</a>
			<div class="search-results__status status__icon--finished">Процедура завершена</div></div>
		</div><nav class="pagination"><button class="pagination__link--active" data-href="?page=0">1</button>
			<button class="pagination__link" data-href="?page=0">1</button></nav>`))
	}))
	t.Cleanup(server.Close)
	endpoint, err := url.Parse(server.URL)
	require.NoError(t, err)

	page, err := New(server.Client(), endpoint).List(t.Context(), source.ListQuery{})
	require.NoError(t, err)
	require.Len(t, page.Observations, 3)
	require.Equal(t, "B2611261053117", page.Observations[0].Number)
	require.Equal(t, "B2611261053117/1", page.Observations[0].Key.ExternalID)
	require.Equal(t, entities.ProcurementStatusOpen, page.Observations[0].Status)
	require.Equal(t, "Прием заявок", page.Observations[0].OriginalStatus)
	require.Nil(t, page.Observations[0].PublishedAt)
	require.NotNil(t, page.Observations[0].Deadline)
	require.Equal(t, time.Date(2026, 12, 2, 13, 0, 0, 0, time.UTC), *page.Observations[0].Deadline)
	require.Equal(t, "B2611261053117/2", page.Observations[1].Key.ExternalID)
	require.Equal(t, entities.ProcurementStatusUnknown, page.Observations[1].Status)
	require.Equal(t, entities.ProcurementStatusClosed, page.Observations[2].Status)
}

func TestCardRecognizesOpenForSubmissions(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<h1 class="lot-expand-text__text">Test lot</h1>
			<div class="lot-statuses"><div class="lot-status lot-status--acceptance">
				Прием заявок 6 дн.</div></div>
			<div class="lot-start-registration lot-card-info">
				<div class="lot-card-info__value">до 02.12.26 16:00 (МСК)</div></div>`))
	}))
	t.Cleanup(server.Close)
	endpoint, err := url.Parse(server.URL)
	require.NoError(t, err)

	card, err := New(server.Client(), endpoint).Card(t.Context(), source.CardQuery{
		Key:     entities.ProcurementKey{Source: ID, ExternalID: "B2511261007149/2"},
		Summary: entities.ProcurementSummary{Status: entities.ProcurementStatusUnknown},
	})
	require.NoError(t, err)
	require.Equal(t, entities.ProcurementStatusOpen, card.Record.Status)
	require.Equal(t, "Прием заявок", card.Record.OriginalStatus)
	require.NotNil(t, card.Record.Deadline)
	require.Equal(t, time.Date(2026, 12, 2, 13, 0, 0, 0, time.UTC), *card.Record.Deadline)
}

func TestTruncatedListCannotCompletePoll(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(
			[]byte(
				`<div class="js-etp-procedure-grid"><div class="js-etp-procedure-grid-item"><a class="search-results__link--description" href="/procedure/B1/1">Test</a></div></div>`,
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
