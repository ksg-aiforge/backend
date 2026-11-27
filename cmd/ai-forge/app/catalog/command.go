// Package catalog wires the store.softline.ru catalog import into the ai-forge command line.
package catalog

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/spf13/cobra"

	"git.limits.run/ksg/ai_forge/backend/cmd/ai-forge/app/agent"
	manager "git.limits.run/ksg/ai_forge/backend/manager/catalog"
	"git.limits.run/ksg/ai_forge/backend/pkg/cockroach"
	"git.limits.run/ksg/ai_forge/backend/pkg/health"
	"git.limits.run/ksg/ai_forge/backend/pkg/metricserver"
	"git.limits.run/ksg/ai_forge/backend/pkg/runtime"
	"git.limits.run/ksg/ai_forge/backend/pkg/s3"
	catalogsvc "git.limits.run/ksg/ai_forge/backend/service/catalog"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/worker"
	cockroachStorage "git.limits.run/ksg/ai_forge/backend/storage/cockroach"
	s3Storage "git.limits.run/ksg/ai_forge/backend/storage/s3"
)

const (
	pageTimeout    = 60 * time.Second
	sitemapTimeout = 3 * time.Minute
	metricsPeriod  = 30 * time.Second
)

// NewCommand builds the catalog commands with shared config and debug flags.
func NewCommand(version string) *cobra.Command {
	flags := agent.NewFlags()
	options := newOptions()
	command := &cobra.Command{
		Use:   "catalog",
		Short: "Run the store.softline.ru catalog crawler",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			spacing, err := options.validate()
			if err != nil {
				return err
			}
			config, err := loadConfig(flags.Config)
			if err != nil {
				return err
			}

			log := flags.Logger()
			log.InfoContext(cmd.Context(), "starting catalog crawler", slog.String("version", version))

			return run(cmd.Context(), config, options, spacing, log)
		},
	}
	flags.Register(command.PersistentFlags())
	options.register(command.Flags())
	command.AddCommand(
		newSearchIndexCommand(&flags),
		newImportCommand(&flags, version),
		newStatusCommand(&flags),
		newFeedCommand(&flags),
	)

	return command
}

// errSeedDone stops the group after `--seed only` has queued the files; run turns it into a clean exit.
var errSeedDone = errors.New("seeding finished")

// logResume tells in one line that the service continues with the stored queue rather than starting an import.
func logResume(ctx context.Context, log *slog.Logger, source counterSource) {
	counters, err := source.Counters(ctx)
	if err != nil {
		log.WarnContext(ctx, "reading catalog counters at start", slog.Any("error", err))

		return
	}

	log.InfoContext(ctx, fmt.Sprintf("resuming crawl: queued=%d, leased=%d, products=%d",
		sumCounts(counters.Queued), sumCounts(counters.Leased), counters.Products))
}

// seedQueue runs the seeding step of the chosen mode. done tells that the process has nothing else to do
// (--seed only); a failed file in that mode is an error, because the one-off run has to be complete.
func seedQueue(ctx context.Context, log *slog.Logger, seeder *catalogsvc.Seeder, mode string) (bool, error) {
	if mode == seedOff {
		log.InfoContext(ctx, "seeding is off: the sitemap is not read")

		return false, nil
	}

	report, err := seeder.Run(ctx)
	if err != nil && ctx.Err() == nil {
		log.WarnContext(ctx, "seeding catalog queue", slog.Any("error", err))
	}
	log.InfoContext(ctx, "catalog seeding finished",
		slog.Int("files", report.Files), slog.Int("skipped", report.Skipped), slog.Int("inserted", report.Inserted))

	if mode != seedOnly {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("seeding catalog queue: %w", err)
	}

	return true, nil
}

func sumCounts(byPriority map[int]int64) int64 {
	var total int64
	for _, count := range byPriority {
		total += count
	}

	return total
}

func run(ctx context.Context, config *config, options Options, spacing time.Duration, log *slog.Logger) error {
	client, err := s3.New(config.S3)
	if err != nil {
		return fmt.Errorf("initializing object storage: %w", err)
	}
	db, err := cockroach.New(ctx, config.Cockroach, log)
	if err != nil {
		return fmt.Errorf("initializing transactional storage: %w", err)
	}
	defer func() { _ = db.Close() }()

	store := cockroachStorage.New(log, db)
	registry := prometheus.NewRegistry()
	registry.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
	)
	metrics := newMetrics(registry)

	crawler := manager.New(store, s3Storage.New(client))
	settings := options.crawlSettings(spacing, log)
	seeder := newSeeder(store, options, log)

	// Seeding and crawling share one service: the group stops everything when any service returns, and Crawl
	// only returns once the context ends, including while it is paused after a burst of failures.
	service := runtime.ServiceFunc(func(ctx context.Context) error {
		logResume(ctx, log, store)

		if done, seedErr := seedQueue(ctx, log, seeder, options.Seed); seedErr != nil || done {
			if seedErr != nil {
				return seedErr
			}

			return errSeedDone
		}

		return crawler.Crawl(ctx, settings)
	})

	services := []runtime.Service{
		service,
		worker.NewScheduler(log, "collecting catalog metrics",
			func(ctx context.Context) error { return metrics.collect(ctx, store) }, metricsPeriod),
		health.NewServer(config.Health, log, db.DB),
		metricserver.NewServer(config.Metrics, log, registry),
	}
	group, err := runtime.NewGroup(runtime.Logger[runtime.Group](log), runtime.Services[runtime.Group](services...))
	if err != nil {
		return fmt.Errorf("assembling catalog services: %w", err)
	}
	process, err := runtime.NewRuntime(runtime.Logger[runtime.Runtime](log), group)
	if err != nil {
		return fmt.Errorf("assembling catalog runtime: %w", err)
	}
	if err = process.Run(ctx); err != nil && !errors.Is(err, errSeedDone) {
		return fmt.Errorf("running catalog crawler: %w", err)
	}

	return nil
}

func newSeeder(store catalogsvc.SeedStore, options Options, log *slog.Logger) *catalogsvc.Seeder {
	client := source.NewPublicClientWithConns(sitemapTimeout, 0, 1)
	return catalogsvc.NewSeeder(client, store, catalogsvc.SeederSettings{
		BaseURL:         options.BaseURL,
		UserAgent:       options.UserAgent,
		PriorityVendors: options.vendors(),
		SeedLimit:       options.SeedLimit,
		Force:           options.Reseed,
		Logger:          log,
	})
}

func (o *Options) crawlSettings(spacing time.Duration, log *slog.Logger) manager.CrawlSettings {
	client := source.NewPublicClientWithConns(pageTimeout, spacing, o.Workers)
	return manager.CrawlSettings{
		Fetcher:         catalogsvc.NewFetcher(client, o.UserAgent),
		PageTimeout:     pageTimeout,
		Workers:         o.Workers,
		MaxFailureRatio: o.MaxFailureRatio,
		Pause:           o.FailurePause,
		SkipRaw:         !o.StoreRaw,
		Logger:          log,
	}
}
