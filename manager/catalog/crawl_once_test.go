package catalog_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/manager/catalog"
	"git.limits.run/ksg/ai_forge/backend/storage"
)

type onceStore struct {
	storage.Catalog

	claim    func() ([]entities.CatalogClaim, error)
	pending  func() (bool, error)
	complete func() error
	fail     func(entities.CatalogFailure) error
}

func (s onceStore) Claim(context.Context, int, time.Duration) ([]entities.CatalogClaim, error) {
	return s.claim()
}

func (s onceStore) HasPending(context.Context) (bool, error) { return s.pending() }

func (s onceStore) Complete(context.Context, entities.CatalogClaim, entities.CatalogProduct) error {
	return s.complete()
}

func (s onceStore) Fail(_ context.Context, _ entities.CatalogClaim, failure entities.CatalogFailure) error {
	return s.fail(failure)
}

type fetchFunc func(context.Context, string) ([]byte, error)

func (f fetchFunc) Fetch(ctx context.Context, url string) ([]byte, error) { return f(ctx, url) }

func onceSettings() catalog.CrawlSettings {
	return catalog.CrawlSettings{
		Workers:  1,
		IdleWait: time.Millisecond,
		SkipRaw:  true,
		Fetcher:  fetchFunc(func(context.Context, string) ([]byte, error) { return nil, nil }),
		Parse: func([]byte, string) (entities.CatalogProduct, error) {
			return entities.CatalogProduct{ProductID: 1}, nil
		},
	}
}

func TestCrawlOnceWaitsForUnavailableWorkAndStaleClaims(t *testing.T) {
	var claims, checks, completions int
	store := onceStore{
		claim: func() ([]entities.CatalogClaim, error) {
			claims++
			if claims == 2 || claims == 4 {
				return []entities.CatalogClaim{{URL: "https://example.org/card-1", Attempt: claims}}, nil
			}
			return nil, nil
		},
		pending: func() (bool, error) {
			checks++
			return completions < 2, nil
		},
		complete: func() error {
			completions++
			if completions == 1 {
				return storage.ErrStaleLease
			}
			return nil
		},
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	require.NoError(t, catalog.New(store, nil).CrawlOnce(ctx, onceSettings()))
	require.Equal(t, 2, completions)
	require.Equal(t, 3, checks)
}

func TestCrawlOnceFailsOnQueueErrors(t *testing.T) {
	dbErr := errors.New("database unavailable")
	for _, operation := range []string{"claim", "pending", "complete", "fail"} {
		t.Run(operation, func(t *testing.T) {
			settings := onceSettings()
			if operation == "fail" {
				settings.Parse = func([]byte, string) (entities.CatalogProduct, error) {
					return entities.CatalogProduct{}, errors.New("bad card")
				}
			}
			store := onceStore{
				claim: func() ([]entities.CatalogClaim, error) {
					switch operation {
					case "claim":
						return nil, dbErr
					case "pending":
						return nil, nil
					default:
						return []entities.CatalogClaim{{URL: "https://example.org/card-1"}}, nil
					}
				},
				pending:  func() (bool, error) { return false, dbErr },
				complete: func() error { return dbErr },
				fail:     func(entities.CatalogFailure) error { return dbErr },
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			require.ErrorIs(t, catalog.New(store, nil).CrawlOnce(ctx, settings), dbErr)
		})
	}
}

func TestCrawlOnceDoesNotSucceedOnCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	store := onceStore{
		claim: func() ([]entities.CatalogClaim, error) { return nil, nil },
		pending: func() (bool, error) {
			cancel()
			return false, nil
		},
	}
	require.ErrorIs(t, catalog.New(store, nil).CrawlOnce(ctx, onceSettings()), context.Canceled)
}

func TestCrawlOnceReportsTerminalFailureWithoutBlockingDrain(t *testing.T) {
	settings := onceSettings()
	settings.Parse = func([]byte, string) (entities.CatalogProduct, error) {
		return entities.CatalogProduct{}, errors.New("invalid card")
	}
	var failure entities.CatalogFailure
	store := onceStore{
		claim: func() ([]entities.CatalogClaim, error) {
			if failure.Reason != "" {
				return nil, nil
			}
			return []entities.CatalogClaim{{URL: "https://example.org/card-1"}}, nil
		},
		pending: func() (bool, error) { return failure.RetryAt != nil, nil },
		fail: func(got entities.CatalogFailure) error {
			failure = got
			return nil
		},
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	require.NoError(t, catalog.New(store, nil).CrawlOnce(ctx, settings))
	require.Equal(t, entities.CatalogFailure{Reason: "parse_error"}, failure)
}

type failingObjects struct{}

func (failingObjects) Store(context.Context, []byte, string) (entities.ProcurementObject, error) {
	return entities.ProcurementObject{}, errors.New("object storage unavailable")
}

func TestCrawlOncePreservesS3RetryAtDeadline(t *testing.T) {
	settings := onceSettings()
	settings.SkipRaw = false
	var failure entities.CatalogFailure
	store := onceStore{
		claim: func() ([]entities.CatalogClaim, error) {
			if failure.RetryAt != nil {
				return nil, nil
			}
			return []entities.CatalogClaim{{URL: "https://example.org/card-1"}}, nil
		},
		pending: func() (bool, error) { return failure.RetryAt != nil, nil },
		fail: func(got entities.CatalogFailure) error {
			failure = got
			return nil
		},
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	require.ErrorIs(t, catalog.New(store, failingObjects{}).CrawlOnce(ctx, settings), context.DeadlineExceeded)
	require.Equal(t, "storage_error", failure.Reason)
	require.NotNil(t, failure.RetryAt)
}
