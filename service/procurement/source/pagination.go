package source

import (
	"errors"
	"strconv"
	"strings"
	"time"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

func PageNumber(cursor string) (int, error) {
	if cursor == "" {
		return 1, nil
	}
	page, err := strconv.Atoi(cursor)
	if err != nil || page < 1 {
		return 0, errors.New("invalid marketplace page number")
	}

	return page, nil
}

func (page *ListPage) SetPageBoundary(query ListQuery, current int, last bool) {
	if last || alreadyBeforeWindow(query, page.Observations) {
		page.End = true
		return
	}

	page.NextCursor = strconv.Itoa(current + 1)
}

func alreadyBeforeWindow(query ListQuery, observations []entities.ProcurementSummary) bool {
	if query.Mode != entities.ProcurementPollIncremental || query.From.IsZero() || len(observations) == 0 {
		return false
	}

	for _, entry := range observations {
		if entry.PublishedAt == nil || !entry.PublishedAt.Before(query.From) {
			return false
		}
	}

	return true
}

func ParseDate(value string) *time.Time {
	parsed, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(value))
	if err != nil {
		return nil
	}
	utc := parsed.UTC()

	return &utc
}

func ParseMoscowDate(value string) *time.Time {
	if parsed := ParseDate(value); parsed != nil {
		return parsed
	}
	text := strings.Join(strings.Fields(value), " ")
	moscow := time.FixedZone("MSK", 3*60*60)
	for _, layout := range []string{
		"02.01.2006 15:04:05 -07:00",
		"2.1.2006 15:04:05",
		"2.1.2006 15:04",
		"2.1.2006",
		"2006-01-02 15:04:05",
	} {
		parsed, err := time.ParseInLocation(layout, text, moscow)
		if err == nil {
			at := parsed.UTC()
			return &at
		}
	}

	return nil
}
