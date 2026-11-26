package cockroach

import (
	"context"
	"fmt"
	"time"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

func (s *Storage) Counters(ctx context.Context) (entities.CatalogCounters, error) {
	counters := entities.CatalogCounters{
		Queued: make(map[int]int64), Leased: make(map[int]int64), GaveUp: make(map[int]int64),
		Errors: make(map[string]int64),
	}
	db := s.connection(ctx)

	var work []struct {
		Priority int   `db:"priority"`
		Queued   int64 `db:"queued"`
		Leased   int64 `db:"leased"`
		GaveUp   int64 `db:"gave_up"`
	}
	err := db.SelectContext(ctx, &work, `
		SELECT priority,
			count(*) FILTER (WHERE retry_at IS NOT NULL AND (lease_until IS NULL OR lease_until <= now())) AS queued,
			count(*) FILTER (WHERE retry_at IS NOT NULL AND lease_until > now()) AS leased,
			count(*) FILTER (WHERE retry_at IS NULL) AS gave_up
		FROM catalog_work GROUP BY priority
	`)
	if err != nil {
		return counters, fmt.Errorf("counting catalog work: %w", err)
	}
	for _, row := range work {
		counters.Queued[row.Priority], counters.Leased[row.Priority], counters.GaveUp[row.Priority] =
			row.Queued, row.Leased, row.GaveUp
	}

	var failures []struct {
		Error string `db:"last_error"`
		Count int64  `db:"count"`
	}
	err = db.SelectContext(ctx, &failures,
		"SELECT last_error, count(*) AS count FROM catalog_work WHERE last_error IS NOT NULL GROUP BY last_error")
	if err != nil {
		return counters, fmt.Errorf("counting catalog errors: %w", err)
	}
	for _, row := range failures {
		counters.Errors[row.Error] = row.Count
	}

	var totals struct {
		Products int64      `db:"products"`
		Priced   int64      `db:"priced"`
		Removed  int64      `db:"removed"`
		Last     *time.Time `db:"last"`
	}
	err = db.GetContext(ctx, &totals, `
		SELECT count(*) AS products,
			count(*) FILTER (WHERE removed_at IS NULL AND price > 0) AS priced,
			count(*) FILTER (WHERE removed_at IS NOT NULL) AS removed,
			max(fetched_at) AS last
		FROM catalog_products
	`)
	if err != nil {
		return counters, fmt.Errorf("counting catalog products: %w", err)
	}
	counters.Products, counters.Priced, counters.Removed, counters.LastFetchedAt =
		totals.Products, totals.Priced, totals.Removed, totals.Last

	return counters, nil
}
