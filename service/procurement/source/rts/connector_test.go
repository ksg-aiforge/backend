package rts

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/service/procurement/source"
)

func TestRTSOriginalIdentity(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(
			[]byte(`<input name="Page" value="1"><input name="PageSize" value="20"><input name="AllCount" value="1">
			<div class="card-item">
			<a href="https://market-lk.rts-tender.ru/Handler.ashx?Id=10914444">Original</a>
			<div class="card-item__title" data-annotation="PurchaseName">Test procurement</div>
			<a class="card-item__button" href="/search/number/l15463332-3-9-1/">Details</a>
		</div>`),
		)
	}))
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
