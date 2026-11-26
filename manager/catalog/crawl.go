package catalog

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/catalog/parser"
)

const (
	defaultWorkers      = 16
	defaultBatch        = 2
	defaultLease        = 5 * time.Minute
	defaultPageTimeout  = 60 * time.Second
	leaseReserve        = time.Minute
	defaultIdleWait     = 30 * time.Second
	defaultWindow       = 200
	defaultFailureRatio = 0.5
	defaultPause        = 10 * time.Minute
)

// PageFetcher downloads one card page; a non-200 answer is reported as *source.HTTPError.
type PageFetcher interface {
	Fetch(ctx context.Context, pageURL string) ([]byte, error)
}

// CrawlSettings tunes the crawler; zero values select the defaults noted on each field. The request rate is
// limited by the HTTP client behind Fetcher, not here.
type CrawlSettings struct {
	Fetcher PageFetcher
	// Parse turns a page into a product; parser.Parse when nil.
	Parse func(page []byte, pageURL string) (entities.CatalogProduct, error)
	// Workers is the number of concurrent workers (16).
	Workers int
	// Batch is the number of work items a worker claims at once (2).
	Batch int
	// Lease is how long a claimed item belongs to a worker (5 minutes). It is raised to at least
	// Batch*PageTimeout plus a minute, so that an item cannot expire while the worker is still on the batch.
	Lease time.Duration
	// PageTimeout is the longest one page request may take, the timeout of the HTTP client behind Fetcher
	// (60 seconds). It only feeds the lease check.
	PageTimeout time.Duration
	// IdleWait is the pause of a worker that found no work or could not reach the store (30 seconds).
	IdleWait time.Duration
	// FailureWindow is the number of recent requests that are judged together (200).
	FailureWindow int
	// MaxFailureRatio is the share of failed requests (network, 5xx, 429, 403) in the window above which
	// the crawler pauses (0.5); a value of 1 or more disables the pause.
	MaxFailureRatio float64
	// Pause is how long the whole crawler waits after the failure ratio is exceeded (10 minutes).
	Pause time.Duration
	// SkipRaw leaves the downloaded page out of the object storage; the product then has an empty RawKey.
	SkipRaw bool
	Logger  *slog.Logger
	// Now is the clock for retry times and fetch times; time.Now when nil.
	Now func() time.Time
}

func (s CrawlSettings) withDefaults() CrawlSettings {
	if s.Parse == nil {
		s.Parse = parser.Parse
	}
	s.Workers = positiveOr(s.Workers, defaultWorkers)
	s.Batch = positiveOr(s.Batch, defaultBatch)
	s.FailureWindow = positiveOr(s.FailureWindow, defaultWindow)
	s.PageTimeout = durationOr(s.PageTimeout, defaultPageTimeout)
	s.Lease = max(durationOr(s.Lease, defaultLease), time.Duration(s.Batch)*s.PageTimeout+leaseReserve)
	s.IdleWait = durationOr(s.IdleWait, defaultIdleWait)
	s.Pause = durationOr(s.Pause, defaultPause)
	if s.MaxFailureRatio <= 0 {
		s.MaxFailureRatio = defaultFailureRatio
	}
	if s.Logger == nil {
		s.Logger = slog.Default()
	}
	if s.Now == nil {
		s.Now = time.Now
	}

	return s
}

func positiveOr(value, fallback int) int {
	if value > 0 {
		return value
	}

	return fallback
}

func durationOr(value, fallback time.Duration) time.Duration {
	if value > 0 {
		return value
	}

	return fallback
}

type crawler struct {
	*Manager

	settings    CrawlSettings
	window      *failureWindow
	gate        *gate
	stopOnDrain context.CancelFunc
}

// Crawl downloads, parses and stores the queued cards until ctx ends; it returns nil then. Cards that fail
// are retried or given up on according to the failure policy, and when too many requests fail the crawler
// pauses inside the process instead of returning.
func (m *Manager) Crawl(ctx context.Context, settings CrawlSettings) error {
	return m.crawl(ctx, settings, false)
}

// CrawlOnce finishes after all nonterminal queue entries have been processed.
func (m *Manager) CrawlOnce(ctx context.Context, settings CrawlSettings) error {
	return m.crawl(ctx, settings, true)
}

func (m *Manager) crawl(ctx context.Context, settings CrawlSettings, once bool) error {
	workerCtx, stop := context.WithCancel(ctx)
	defer stop()
	settings = settings.withDefaults()
	c := &crawler{
		Manager:  m,
		settings: settings,
		window:   newFailureWindow(settings.FailureWindow),
		gate:     &gate{now: time.Now},
	}
	if once {
		c.stopOnDrain = stop
	}

	var firstErr error
	var failed sync.Once
	var wg sync.WaitGroup
	for range settings.Workers {
		wg.Go(func() {
			if err := c.work(workerCtx); err != nil && !errors.Is(err, workerCtx.Err()) {
				failed.Do(func() {
					firstErr = err
					stop()
				})
			}
		})
	}
	wg.Wait()
	if once && firstErr == nil {
		return ctx.Err()
	}

	return firstErr
}

func (c *crawler) work(ctx context.Context) error {
	for {
		claims, err := c.waitForClaims(ctx)
		if err != nil || len(claims) == 0 {
			return err
		}

		for _, claim := range claims {
			// Items left over after a pause or shutdown keep their lease and come back when it expires.
			if ctx.Err() != nil || c.gate.remaining() > 0 {
				break
			}

			failure, processErr := c.process(ctx, claim)
			if processErr != nil {
				return processErr
			}
			c.observe(ctx, failure)
		}
	}
}

func (c *crawler) waitForClaims(ctx context.Context) ([]entities.CatalogClaim, error) {
	for c.gate.wait(ctx) {
		claims, err := c.store.Claim(ctx, c.settings.Batch, c.settings.Lease)
		if err != nil {
			if claimErr := c.storeError(ctx, "claiming catalog work", "", err); claimErr != nil {
				return nil, claimErr
			}
		} else {
			if len(claims) > 0 {
				return claims, nil
			}
			if done, drainErr := c.checkDrain(ctx); done || drainErr != nil {
				return nil, drainErr
			}
		}
		if !sleep(ctx, c.settings.IdleWait) {
			break
		}
	}

	return nil, nil
}

func (c *crawler) checkDrain(ctx context.Context) (bool, error) {
	if c.stopOnDrain == nil {
		return false, nil
	}
	pending, err := c.store.HasPending(ctx)
	if err != nil {
		return false, c.storeError(ctx, "checking catalog drain", "", err)
	}
	if !pending {
		c.stopOnDrain()
	}

	return !pending, nil
}

// observe feeds the failure window and starts the pause when it trips.
func (c *crawler) observe(ctx context.Context, failed bool) {
	if !c.window.record(failed, c.settings.MaxFailureRatio) {
		return
	}

	c.gate.pause(c.settings.Pause)
	c.settings.Logger.WarnContext(ctx, "too many failed catalog requests, crawler paused",
		slog.Int("window", c.settings.FailureWindow),
		slog.Float64("max_failure_ratio", c.settings.MaxFailureRatio),
		slog.Duration("pause", c.settings.Pause),
	)
}
