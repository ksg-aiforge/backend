package fabrikant

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/service/procurement/source"
)

func TestRegistryDoesNotCompleteAnIncompleteWindow(t *testing.T) {
	for _, tc := range []struct {
		name  string
		total int
	}{
		{"saturated_day", 2001},
		{"missing_total", 1170},
		{"missing_tail_total", 1170},
		{"ignored_asc", 1170},
		{"removed_head", 1170},
		{"repeated_page", 1170},
		{"early_last_page", 1170},
		{"repeated_overlap", 1170},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				writeMutableRegistry(w, r, tc.name, tc.total)
			}))
			t.Cleanup(server.Close)
			host, err := url.Parse(server.URL)
			require.NoError(t, err)
			connector := New(server.Client(), host)
			query := source.ListQuery{
				PublishedSince: time.Date(2026, time.November, 27, 2, 0, 0, 0, time.UTC),
				To:             time.Date(2026, time.November, 27, 20, 0, 0, 0, time.UTC),
			}
			for range 230 {
				page, listErr := connector.List(t.Context(), query)
				if listErr != nil {
					require.False(t, page.End)
					require.Empty(t, page.NextCursor)
					require.Empty(t, page.Observations)
					require.NotEmpty(t, page.Raw)
					return
				}
				require.False(t, page.End, "an unconfirmed window cannot complete")
				require.NotEmpty(t, page.NextCursor)
				query.Cursor = page.NextCursor
			}
			t.Fatal("expected a registry validation error")
		})
	}
}

func writeMutableRegistry(w http.ResponseWriter, r *http.Request, scenario string, total int) {
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	asc := r.URL.Query().Get("dir") == "asc"
	first := (page - 1) * 10
	shift := 0
	if scenario == "removed_head" && asc {
		total--
		shift = 1
	}
	if scenario == "repeated_page" && page == 2 {
		first = 0
	}

	_, _ = fmt.Fprint(w, `<div class="mte-grid"><table>`)
	for index := first; index < min(first+10, total); index++ {
		rank := index
		if asc && scenario != "ignored_asc" {
			rank = total - 1 - index
		}
		if scenario == "repeated_overlap" && asc && page == 19 && index == first+1 {
			rank++
		}
		rank += shift
		at := time.Date(2026, time.November, 27, 22, 0, 0, 0, time.UTC).Add(-time.Duration(rank) * time.Second)
		_, _ = fmt.Fprintf(w,
			`<tr><td class="row-publication_datetime">%s<span class="tz">(MSK+00:00)</span></td>`+
				`<td><a href="/44/procedure/zmo/%d">Row</a></td></tr>`,
			at.Format("02.01.2006 15:04:05"), rank+1)
	}
	_, _ = fmt.Fprint(w, "</table>")
	if scenario != "missing_total" && (scenario != "missing_tail_total" || !asc) {
		_, _ = fmt.Fprintf(w, `<span class="input-group-addon">Всего: %d</span>`, total)
	}
	_, _ = fmt.Fprintf(w, `<ul class="mte-grid-paginator"><li class="active">%d</li>`, page)
	if page >= min((total+9)/10, 100) || (scenario == "early_last_page" && page == 3) {
		_, _ = fmt.Fprint(w, `<li class="disabled">→</li>`)
	} else {
		_, _ = fmt.Fprintf(w, `<li><a href="?page=%d">→</a></li>`, page+1)
	}
	_, _ = fmt.Fprint(w, "</ul></div>")
}

func TestRegistryRequiresCoverageOfTheHistoricalWindow(t *testing.T) {
	connector, _ := newRegistry(t, map[string]int{
		"25.11.2026..27.11.2026": 1205,
		"27.11.2026..27.11.2026": 5,
		"25.11.2026..26.11.2026": 1200,
		"26.11.2026..26.11.2026": 1170,
		"25.11.2026..25.11.2026": 5,
	})
	query := source.ListQuery{
		PublishedSince: time.Date(2026, time.November, 25, 2, 0, 0, 0, time.UTC),
		To:             time.Date(2026, time.November, 27, 20, 0, 0, 0, time.UTC),
	}
	for range 230 {
		page, err := connector.List(t.Context(), query)
		if err != nil {
			require.ErrorContains(t, err, "window coverage")
			require.False(t, page.End)
			require.NotEmpty(t, page.Raw)
			return
		}
		require.False(t, page.End, "the day totals do not cover the historical window")
		query.Cursor = page.NextCursor
	}
	t.Fatal("expected a registry coverage error")
}

func TestRegistrySupportsTwoThousandRowsInOneDay(t *testing.T) {
	connector, _ := newRegistry(t, map[string]int{"27.11.2026..27.11.2026": 2000})
	day := time.Date(2026, time.November, 27, 10, 0, 0, 0, time.UTC)
	query := source.ListQuery{PublishedSince: day, To: day}
	require.Equal(t, 201, readAll(t, connector, query))
}

func TestRegistryRejectsCursorFromPreviousScan(t *testing.T) {
	connector, registry := newRegistry(t, map[string]int{"..": 12})
	first, err := connector.List(t.Context(), source.ListQuery{})
	require.NoError(t, err)
	second, err := connector.List(t.Context(), source.ListQuery{})
	require.NoError(t, err)
	require.NotEmpty(t, second.NextCursor)
	require.NotEqual(t, first.NextCursor, second.NextCursor)

	_, err = connector.List(t.Context(), source.ListQuery{Cursor: first.NextCursor})
	require.ErrorContains(t, err, "invalid or expired")
	require.Len(t, registry.requests, 2)
	last, err := connector.List(t.Context(), source.ListQuery{Cursor: second.NextCursor})
	require.NoError(t, err)
	require.True(t, last.End)
	require.Len(t, last.Observations, 2)
}

func TestRegistryMovingHeadDoesNotInvalidateHistory(t *testing.T) {
	for _, changeOnDayPage := range []int{1, 2} {
		t.Run(strconv.Itoa(changeOnDayPage), func(t *testing.T) {
			const whole = "26.11.2026..27.11.2026"
			const head = "27.11.2026..27.11.2026"
			const history = "26.11.2026..26.11.2026"
			registry := &fakeRegistry{totals: map[string]int{whole: 1175, head: 1170, history: 5}}
			handler := registry.handler(t)
			changed := false
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				q := r.URL.Query()
				if !changed && q.Get("publication_datetime-from") == "27.11.2026" &&
					q.Get("page") == strconv.Itoa(changeOnDayPage) {

					registry.totals[head]++
					changed = true
				}
				handler(w, r)
			}))
			t.Cleanup(server.Close)
			endpoint, err := url.Parse(server.URL)
			require.NoError(t, err)
			connector := New(server.Client(), endpoint)
			records := readRegistryIDs(t, connector, source.ListQuery{
				PublishedSince: time.Date(2026, time.November, 26, 2, 0, 0, 0, time.UTC),
				To:             time.Date(2026, time.November, 27, 20, 0, 0, 0, time.UTC),
			})
			require.Len(t, records, 1176)
			require.Equal(t, whole+" desc 1", registry.requests[0])
			require.NotContains(t, registry.requests[1:], whole+" desc 1")
		})
	}
}

func readRegistryIDs(t *testing.T, connector *Connector, query source.ListQuery) map[string]struct{} {
	t.Helper()
	seen := make(map[string]struct{})
	for range 250 {
		page, err := connector.List(t.Context(), query)
		require.NoError(t, err)
		for _, row := range page.Observations {
			require.NotContains(t, seen, row.Key.ExternalID)
			seen[row.Key.ExternalID] = struct{}{}
		}
		if page.End {
			return seen
		}
		require.NotEmpty(t, page.NextCursor)
		query.Cursor = page.NextCursor
	}
	t.Fatal("expected the scan to reach the end")
	return nil
}

func TestRegistryRejectsMalformedAndConflictingEmptyTotals(t *testing.T) {
	for _, totals := range []string{
		`<span class="input-group-addon">Всего: 0</span><span class="input-group-addon">Всего: 10</span>`,
		`<span class="input-group-addon">Всего: 1 0</span>`,
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = fmt.Fprint(w, `<div class="mte-grid">`, totals, `<table><tr>
				<td class="mte-grid-notfound">Данных не найдено</td></tr></table></div>`)
		}))
		t.Cleanup(server.Close)
		endpoint, err := url.Parse(server.URL)
		require.NoError(t, err)
		page, err := New(server.Client(), endpoint).List(t.Context(), source.ListQuery{})
		require.ErrorContains(t, err, "total")
		require.False(t, page.End)
		require.NotEmpty(t, page.Raw)
	}
}

func TestRegistryValidatesUnpaginatedSinglePage(t *testing.T) {
	const emptyPager = `<div class="mte-grid-paginator"><ul class="pagination pull-left"></ul></div>`
	for _, tc := range []struct {
		name  string
		total int
		pager string
		valid bool
	}{
		{name: "single page", total: 1, pager: emptyPager, valid: true},
		{name: "missing rows", total: 2, pager: emptyPager},
		{name: "missing navigation", total: 11, pager: emptyPager},
		{name: "different page", total: 1, pager: `<div class="mte-grid-paginator"><li class="active">2</li></div>`},
		{
			name: "contradictory second pager", total: 1, pager: emptyPager +
				`<div class="mte-grid-paginator"><ul class="pagination"><li><a href="?page=2">→</a></li></ul></div>`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = fmt.Fprintf(w, `<div class="mte-grid"><table><tr>
					<td class="row-publication_datetime">15.11.2026 10:00:00<span class="tz">(MSK+00:00)</span></td>
					<td><a href="/44/procedure/zmo/1">Example</a></td></tr></table>
					<span class="input-group-addon">Всего: %d</span>
					<div class="mte-grid-paginator"></div>%s</div>`, tc.total, tc.pager)
			}))
			t.Cleanup(server.Close)
			endpoint, err := url.Parse(server.URL)
			require.NoError(t, err)
			page, err := New(server.Client(), endpoint).List(t.Context(), source.ListQuery{})
			require.NotEmpty(t, page.Raw)
			if tc.valid {
				require.NoError(t, err)
				require.True(t, page.End)
				require.Len(t, page.Observations, 1)
			} else {
				require.Error(t, err)
				require.False(t, page.End)
				require.Empty(t, page.Observations)
			}
		})
	}
}
