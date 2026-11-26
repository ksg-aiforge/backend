package cockroach

import (
	"context"
	"crypto/rand"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/storage"
)

const catalogSeedBatch = 2000

var _ storage.Catalog = (*Storage)(nil)

func (s *Storage) SeedFile(
	ctx context.Context, file string, urls []entities.CatalogSeedURL, force bool,
) (int, bool, error) {

	inserted, already := 0, false
	err := s.RunInTx(ctx, func(ctx context.Context) error {
		inserted, already = 0, false
		db := s.connection(ctx)

		var seeded int
		err := db.GetContext(ctx, &seeded, "SELECT count(*) FROM catalog_seed WHERE file = $1", file)
		if err != nil {
			return fmt.Errorf("checking catalog seed: %w", err)
		}
		if seeded > 0 && !force {
			already = true
			return nil
		}

		for start := 0; start < len(urls); start += catalogSeedBatch {
			batch := urls[start:min(start+catalogSeedBatch, len(urls))]
			var count int
			if count, err = s.seedBatch(ctx, batch); err != nil {
				return err
			}
			inserted += count
		}

		_, err = db.ExecContext(ctx, `
			UPSERT INTO catalog_seed (file, seeded_at, urls) VALUES ($1, now(), $2)
		`, file, len(urls))
		if err != nil {
			return fmt.Errorf("recording catalog seed: %w", err)
		}

		return nil
	})
	if err != nil {
		return 0, false, err
	}

	return inserted, already, nil
}

func (s *Storage) SeededFiles(ctx context.Context) (map[string]struct{}, error) {
	var files []string
	if err := s.connection(ctx).SelectContext(ctx, &files, "SELECT file FROM catalog_seed"); err != nil {
		return nil, fmt.Errorf("listing catalog seed files: %w", err)
	}

	seeded := make(map[string]struct{}, len(files))
	for _, file := range files {
		seeded[file] = struct{}{}
	}

	return seeded, nil
}

func (s *Storage) seedBatch(ctx context.Context, batch []entities.CatalogSeedURL) (int, error) {
	var query strings.Builder
	args := make([]any, 0, len(batch)*2)
	query.WriteString("INSERT INTO catalog_work (url, priority) SELECT v.url, v.priority FROM (VALUES ")
	for i, item := range batch {
		if i > 0 {
			query.WriteString(", ")
		}
		fmt.Fprintf(&query, "($%d::STRING, $%d::INT8)", i*2+1, i*2+2)
		args = append(args, item.URL, item.Priority)
	}
	query.WriteString(`) AS v (url, priority)
		WHERE NOT EXISTS (SELECT 1 FROM catalog_products p WHERE p.url = v.url)
		ON CONFLICT (url) DO NOTHING`)

	result, err := s.connection(ctx).ExecContext(ctx, query.String(), args...)
	if err != nil {
		return 0, fmt.Errorf("seeding catalog work: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("counting seeded catalog work: %w", err)
	}

	return int(affected), nil
}

func (s *Storage) Claim(ctx context.Context, limit int, lease time.Duration) ([]entities.CatalogClaim, error) {
	token := rand.Text()
	var claims []entities.CatalogClaim
	err := s.RunInTx(ctx, func(ctx context.Context) error {
		claims = claims[:0]
		var rows []struct {
			URL      string `db:"url"`
			Priority int    `db:"priority"`
			Attempt  int    `db:"attempts"`
		}
		err := s.connection(ctx).SelectContext(ctx, &rows, `
			WITH due AS (
				SELECT url FROM catalog_work
				WHERE retry_at <= now() AND (lease_until IS NULL OR lease_until <= now())
				ORDER BY priority, url
				LIMIT $1
			)
			UPDATE catalog_work w SET lease_token = $2, lease_until = now() + $3::INTERVAL, attempts = attempts + 1
			FROM due WHERE w.url = due.url
			RETURNING w.url, w.priority, w.attempts
		`, limit, token, strconv.FormatInt(lease.Milliseconds(), 10)+" milliseconds")
		if err != nil {
			return fmt.Errorf("claiming catalog work: %w", err)
		}

		for _, row := range rows {
			claims = append(claims, entities.CatalogClaim{
				URL: row.URL, Token: token, Attempt: row.Attempt, Priority: row.Priority,
			})
		}

		return nil
	})
	if err != nil {
		return nil, err
	}
	slices.SortFunc(claims, func(a, b entities.CatalogClaim) int {
		if a.Priority != b.Priority {
			return a.Priority - b.Priority
		}

		return strings.Compare(a.URL, b.URL)
	})

	return claims, nil
}

func (s *Storage) HasPending(ctx context.Context) (bool, error) {
	var pending bool
	err := s.connection(ctx).GetContext(ctx, &pending,
		"SELECT EXISTS (SELECT 1 FROM catalog_work WHERE retry_at IS NOT NULL)")
	if err != nil {
		return false, fmt.Errorf("checking pending catalog work: %w", err)
	}

	return pending, nil
}

func (s *Storage) Fail(ctx context.Context, claim entities.CatalogClaim, failure entities.CatalogFailure) error {
	result, err := s.connection(ctx).ExecContext(ctx, `
		UPDATE catalog_work SET lease_token = NULL, lease_until = NULL, retry_at = $3, last_error = $4
		WHERE url = $1 AND lease_token = $2 AND lease_until > now()
	`, claim.URL, claim.Token, failure.RetryAt, failure.Reason)

	return requireLease(result, err, "recording catalog failure")
}
