package fabrikant

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/html"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source"
)

const (
	registryPageSize = 10
	registryMaxPages = 100
	registryMaxRows  = registryPageSize * registryMaxPages
	ascendingMargin  = 2
	registryDate     = "02.01.2006"
	dirDesc          = "desc"
	dirAsc           = "asc"
)

const registryTotalLabel = "Всего:"

var errRegistryChanged = errors.New("fabrikant registry total changed")

var registryTotal = regexp.MustCompile(`^Всего: *([0-9]+|[0-9]{1,3}(?: [0-9]{3})+)$`)

type registryWindow struct {
	day      time.Time
	dir      string
	page     int
	total    int
	received int
	retried  bool
}

type registryScan struct {
	token       string
	from, to    time.Time
	window      registryWindow
	historyOnly bool
	historyBase int
	windowTotal int
	seen        map[string]time.Time
	last        *time.Time
	emitted     map[string]struct{}
}

func moscow() *time.Location {
	return time.FixedZone("MSK", 3*60*60)
}

func dateAtMoscow(at time.Time) time.Time {
	if at.IsZero() {
		return at
	}
	local := at.In(moscow())
	return time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, local.Location())
}

func newRegistryScan(query source.ListQuery) *registryScan {
	from := query.PublishedSince
	if query.Mode == entities.ProcurementPollIncremental && query.From.After(from) {
		from = query.From
	}
	return &registryScan{
		from: dateAtMoscow(from), to: dateAtMoscow(query.To),
		window: registryWindow{dir: dirDesc, page: 1},
		seen:   make(map[string]time.Time),
	}
}

func (c *Connector) List(ctx context.Context, query source.ListQuery) (source.ListPage, error) {
	// The manager holds the source lease. A cursor is valid only within this in-process
	// scan, so saving the cursor does not write all visited IDs to the database.
	c.registryMu.Lock()
	defer c.registryMu.Unlock()

	scan := c.registry
	switch {
	case query.Cursor == "":
		scan = newRegistryScan(query)
	case scan == nil || scan.token != query.Cursor:
		return source.ListPage{}, errors.New("invalid or expired fabrikant registry cursor")
	}
	c.registry = nil

	page, err := c.readRegistryPage(ctx, scan)
	if errors.Is(err, errRegistryChanged) && !scan.window.retried {
		scan.restartWindow()
		err = nil
	}
	if err != nil || page.End {
		return page, err
	}
	scan.token = rand.Text()
	page.NextCursor = scan.token
	c.registry = scan
	return page, nil
}

// Keep the caller's accepted rows and restart coverage for only the affected range.
func (s *registryScan) restartWindow() {
	if s.emitted == nil {
		s.emitted = make(map[string]struct{})
	}
	for id, published := range s.seen {
		if s.containsDay(dateAtMoscow(published)) {
			s.emitted[id] = struct{}{}
			delete(s.seen, id)
		}
	}
	s.window = registryWindow{day: s.window.day, dir: dirDesc, page: 1, retried: true}
	s.last = nil
}

func (c *Connector) readRegistryPage(ctx context.Context, scan *registryScan) (source.ListPage, error) {
	from, to := scan.from, scan.to
	if day := scan.window.day; !day.IsZero() {
		from, to = day, day
	}
	address := c.registryURL(from, to, scan.window.dir, scan.window.page)
	raw, _, err := source.Fetch(ctx, c.client, source.HTTPRequest{Method: http.MethodGet, URL: address})
	result := source.ListPage{Raw: raw.Data, MediaType: raw.MediaType}
	if err != nil {
		return result, err
	}
	root, err := source.ParseHTML(raw.Data)
	if err != nil {
		return result, err
	}
	if source.FirstClass(root, "mte-grid") == nil && source.FirstClass(root, "mte-grid-paginator") == nil {
		return result, errors.New("fabrikant registry markup is missing")
	}

	var rows []entities.ProcurementSummary
	for row := range source.Elements(root, "tr") {
		if summary := c.summary(row); summary.Key.ExternalID != "" {
			rows = append(rows, summary)
		}
	}
	observations, end, err := scan.advance(root, rows)
	if err != nil {
		return result, err
	}
	result.Observations = slices.DeleteFunc(observations, func(row entities.ProcurementSummary) bool {
		_, alreadyEmitted := scan.emitted[row.Key.ExternalID]
		return alreadyEmitted
	})
	result.End = end
	return result, nil
}

func (s *registryScan) advance(
	root *html.Node, rows []entities.ProcurementSummary,
) ([]entities.ProcurementSummary, bool, error) {

	total, err := s.checkedTotal(root, len(rows))
	if err != nil {
		return nil, false, err
	}
	if total == 0 {
		end, finishErr := s.finishWindow()
		return nil, end, finishErr
	}
	last, err := checkRegistryPage(root, s.window.page, total, len(rows))
	if err != nil {
		return nil, false, err
	}
	if s.window.day.IsZero() && total > registryMaxRows {
		if s.from.IsZero() || s.to.IsZero() || s.from.After(s.to) {
			return nil, false, errors.New("fabrikant oversized registry requires a bounded date range")
		}
		if s.historyOnly {
			s.windowTotal = total
		}
		s.window = registryWindow{day: s.to, dir: dirDesc, page: 1}
		return nil, false, nil
	}

	fresh, err := s.acceptRows(rows)
	if err != nil {
		return nil, false, err
	}
	end, err := s.advanceWindow(last)
	return fresh, end, err
}

func (s *registryScan) checkedTotal(root *html.Node, size int) (int, error) {
	total, err := totalRows(root)
	if err != nil {
		return 0, err
	}
	if total == 0 && (size != 0 ||
		source.Text(source.FirstClass(root, "mte-grid-notfound")) != "Данных не найдено") {

		return 0, errors.New("fabrikant registry has no readable total for a nonempty window")
	}
	if s.window.total != 0 && total != s.window.total {
		return 0, fmt.Errorf("%w from %d to %d", errRegistryChanged, s.window.total, total)
	}
	if total == 0 && s.window.page != 1 {
		return 0, errors.New("fabrikant registry returned an empty window after the first page")
	}
	if !s.window.day.IsZero() && total > 2*registryMaxRows {
		return 0, fmt.Errorf("fabrikant registry day %s exceeds coverage limit: %d rows",
			s.window.day.Format(registryDate), total)
	}
	s.window.total = total
	return total, nil
}

func checkRegistryPage(root *html.Node, page, total, size int) (bool, error) {
	// A single-page registry keeps the pager containers but omits navigation.
	if page == 1 && total <= registryPageSize && size == total && emptyRegistryPagination(root) {
		return true, nil
	}
	last, err := pageBoundary(root, page)
	if err != nil {
		return false, err
	}
	reachable := min(total, registryMaxRows)
	expected := min(registryPageSize, max(reachable-(page-1)*registryPageSize, 0))
	if expected == 0 || size != expected || last != (page*registryPageSize >= reachable) {
		return false, fmt.Errorf("fabrikant registry page %d has inconsistent count or boundary (%d/%d rows)",
			page, size, expected)
	}
	return last, nil
}

func emptyRegistryPagination(root *html.Node) bool {
	found := false
	for node := range source.Elements(root, "") {
		if !source.HasClass(node, "mte-grid-paginator") && !source.HasClass(node, "pagination") {
			continue
		}
		found = true
		if source.Text(node) != "" || source.FirstClass(node, "active") != nil {
			return false
		}
		for control := range source.Elements(node, "") {
			switch control.Data {
			case "a", "button", "li":
				return false
			}
		}
	}
	return found
}

func (s *registryScan) acceptRows(rows []entities.ProcurementSummary) ([]entities.ProcurementSummary, error) {
	window := &s.window
	asc := window.dir == dirAsc
	freshCount := len(rows)
	if asc {
		// Positions in the overlapping suffix must already have been seen in DESC.
		freshCount = min(max(window.total-registryMaxRows-(window.page-1)*registryPageSize, 0), len(rows))
	}
	if err := s.checkRows(rows, freshCount); err != nil {
		return nil, err
	}

	fresh := rows[:freshCount]
	if asc {
		slices.Reverse(fresh)
	}
	if len(fresh) > 0 {
		if s.last != nil && fresh[0].PublishedAt.After(*s.last) {
			return nil, errors.New("fabrikant registry moved backward in publication order")
		}
		s.last = fresh[len(fresh)-1].PublishedAt
	}
	return fresh, nil
}

func (s *registryScan) checkRows(rows []entities.ProcurementSummary, freshCount int) error {
	asc := s.window.dir == dirAsc
	overlap := make(map[string]struct{}, len(rows)-freshCount)
	var prev *time.Time
	for i, row := range rows {
		at := row.PublishedAt
		if at == nil || !s.containsDay(dateAtMoscow(*at)) {
			return errors.New("fabrikant registry returned a missing or out-of-window publication date")
		}
		if prev != nil && ((!asc && at.After(*prev)) || (asc && at.Before(*prev))) {
			return errors.New("fabrikant registry did not honor the requested sort direction")
		}
		prev = at
		id := row.Key.ExternalID
		prior, seen := s.seen[id]
		if i < freshCount {
			if seen {
				return errors.New("fabrikant registry returned a repeated row")
			}
			s.seen[id] = *at
			s.window.received++
			continue
		}
		_, repeated := overlap[id]
		if !seen || !at.Equal(prior) || repeated {
			return errors.New("fabrikant registry returned an unexpected ASC overlap")
		}
		overlap[id] = struct{}{}
	}
	return nil
}

func (s *registryScan) containsDay(day time.Time) bool {
	if !s.window.day.IsZero() {
		return day.Equal(s.window.day)
	}
	return !day.Before(s.from) && (s.to.IsZero() || !day.After(s.to))
}

func (s *registryScan) advanceWindow(last bool) (bool, error) {
	w := &s.window
	switch {
	case w.dir == dirAsc && w.page > 1:
		w.page--
	case w.dir == dirDesc && !last:
		w.page++
	case w.dir == dirDesc && w.total > registryMaxRows:
		w.dir = dirAsc
		tailPages := (w.total - registryMaxRows + registryPageSize - 1) / registryPageSize
		w.page = min(tailPages+ascendingMargin, registryMaxPages)
	default:
		return s.finishWindow()
	}
	return false, nil
}

func (s *registryScan) finishWindow() (bool, error) {
	w := s.window
	if w.total != w.received {
		return false, fmt.Errorf("fabrikant registry window coverage: %d of %d rows", w.received, w.total)
	}
	if w.day.After(s.from) {
		prevDay := w.day.AddDate(0, 0, -1)
		if !s.historyOnly {
			// Sample the remaining interval independently of changes in the newest day.
			s.historyOnly = true
			s.historyBase = len(s.seen)
			s.to = prevDay
			s.window = registryWindow{dir: dirDesc, page: 1}
		} else {
			s.window = registryWindow{day: prevDay, dir: dirDesc, page: 1}
		}
		return false, nil
	}
	if count := len(s.seen) - s.historyBase; s.windowTotal != 0 && count != s.windowTotal {
		return false, fmt.Errorf("fabrikant registry window coverage: %d of %d rows in date range",
			count, s.windowTotal)
	}
	return true, nil
}

func totalRows(root *html.Node) (int, error) {
	total, found := 0, false
	for node := range source.Elements(root, "span") {
		if !source.HasClass(node, "input-group-addon") {
			continue
		}
		label := source.Text(node)
		if !strings.HasPrefix(label, registryTotalLabel) {
			continue
		}
		match := registryTotal.FindStringSubmatch(label)
		if match == nil {
			return 0, errors.New("fabrikant registry total is malformed")
		}
		count, err := strconv.Atoi(strings.ReplaceAll(match[1], " ", ""))
		if err != nil || (found && count != total) {
			return 0, errors.New("fabrikant registry totals are invalid or conflicting")
		}
		total, found = count, true
	}
	return total, nil
}
