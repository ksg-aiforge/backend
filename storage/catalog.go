package storage

import (
	"context"
	"time"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

type Catalog interface {
	// SeedFile queues the URLs of one sitemap file once: a file that was already seeded is skipped unless force
	// is set. URLs that are already stored as products are not queued.
	SeedFile(
		ctx context.Context, file string, urls []entities.CatalogSeedURL, force bool,
	) (inserted int, already bool, err error)
	// SeededFiles returns the keys recorded by SeedFile (a trial-run key has the form file#limit=N), so that a
	// restart can tell which sitemap files need no download.
	SeededFiles(ctx context.Context) (map[string]struct{}, error)
	Claim(ctx context.Context, limit int, lease time.Duration) ([]entities.CatalogClaim, error)
	// HasPending includes leased and delayed work. Final refusals do not keep the queue open.
	HasPending(ctx context.Context) (bool, error)
	// Complete stores the product and removes the work item; ErrStaleLease means the lease was lost.
	Complete(ctx context.Context, claim entities.CatalogClaim, product entities.CatalogProduct) error
	Fail(ctx context.Context, claim entities.CatalogClaim, failure entities.CatalogFailure) error
	Counters(ctx context.Context) (entities.CatalogCounters, error)
	// ProductsAfter returns live products with product_id above afterID in ascending order.
	ProductsAfter(
		ctx context.Context, afterID int64, limit int, includeUnpriced bool,
	) ([]entities.CatalogProduct, error)
	// EnsureCategories assigns stable ids to every (category1, category2) pair of the stored products
	// and to every first-level category as the pair (category1, "").
	EnsureCategories(ctx context.Context) (map[[2]string]int64, error)
}
