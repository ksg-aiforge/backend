package procurement

import (
	"context"
	"sort"
	"strings"
	"time"
)

// TenderReadQuery is the read-v1 list query after transport validation.
type TenderReadQuery struct {
	Text            string
	Sources         []string
	IncludeArchived bool
	Page            int
	PageSize        int
}

// TenderReadResult is the manager-owned list representation shared by transports.
type TenderReadResult struct {
	Items []FixtureTender
	Total int
	Now   time.Time
}

// ReadTenders reads one Cockroach snapshot through the existing current-version fixture reader.
func (e *FixtureExporter) ReadTenders(ctx context.Context, now time.Time, query TenderReadQuery) (TenderReadResult, error) {
	if query.Page < 1 {
		query.Page = 1
	}
	if query.PageSize < 1 {
		query.PageSize = 50
	}
	if query.PageSize > 10_000 {
		query.PageSize = 10_000
	}
	file, err := e.Export(ctx, now, 10_000)
	if err != nil {
		return TenderReadResult{}, err
	}
	items := make([]FixtureTender, 0, len(file.Items))
	for _, item := range file.Items {
		if !query.IncludeArchived && !item.DeadlineAt.After(now.AddDate(0, 0, -30)) {
			continue
		}
		if query.Text != "" && !matchesTenderText(item, query.Text) {
			continue
		}
		if len(query.Sources) > 0 && !matchesTenderSource(item, query.Sources) {
			continue
		}
		items = append(items, item)
	}
	sort.SliceStable(items, func(i, j int) bool { return items[i].DeadlineAt.Before(items[j].DeadlineAt) })
	total := len(items)
	start := (query.Page - 1) * query.PageSize
	if start >= total {
		items = []FixtureTender{}
	} else {
		end := min(start+query.PageSize, total)
		items = items[start:end]
	}
	return TenderReadResult{Items: items, Total: total, Now: now.UTC()}, nil
}

func matchesTenderText(item FixtureTender, text string) bool {
	needle := strings.ToLower(strings.TrimSpace(text))
	if needle == "" {
		return true
	}
	if strings.Contains(strings.ToLower(item.Title), needle) || strings.Contains(strings.ToLower(item.Customer.Name), needle) {
		return true
	}
	for _, listing := range item.Listings {
		if strings.Contains(strings.ToLower(listing.Number), needle) {
			return true
		}
	}
	return false
}

func matchesTenderSource(item FixtureTender, sources []string) bool {
	for _, listing := range item.Listings {
		for _, source := range sources {
			if listing.Source == source {
				return true
			}
		}
	}
	return false
}
