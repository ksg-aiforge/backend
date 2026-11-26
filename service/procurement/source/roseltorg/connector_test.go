package roseltorg

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/service/procurement/source"
)

func TestRoseltorgProcedureAndLot(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<div id="auction_search_results" class="js-etp-procedure-grid">
			<div class="js-etp-procedure-grid-item"><a class="search-results__link--description"
				href="/procedure/B2611261053117/1">First lot</a></div>
			<div class="js-etp-procedure-grid-item"><a class="search-results__link--description"
				href="/procedure/B2611261053117/2">Second lot</a></div>
		</div><nav class="pagination"><button class="pagination__link--active" data-href="?page=0">1</button>
			<button class="pagination__link" data-href="?page=0">1</button></nav>`))
	}))
	t.Cleanup(server.Close)
	endpoint, err := url.Parse(server.URL)
	require.NoError(t, err)

	page, err := New(server.Client(), endpoint).List(t.Context(), source.ListQuery{})
	require.NoError(t, err)
	require.Len(t, page.Observations, 2)
	require.Equal(t, "B2611261053117", page.Observations[0].Number)
	require.Equal(t, "B2611261053117/1", page.Observations[0].Key.ExternalID)
	require.Equal(t, "B2611261053117/2", page.Observations[1].Key.ExternalID)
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
