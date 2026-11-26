// Package catalog wires the store.softline.ru catalog import into the ai-forge command line.
package catalog

import (
	"context"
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

// NewCommand builds `ai-forge catalog` and its `status` and `feed` subcommands. The config and debug flags are
// shared by all three; the crawl parameters belong to the service itself.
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
	command.AddCommand(newStatusCommand(&flags), newFeedCommand(&flags))

	return command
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
	fetcher := catalogsvc.NewFetcher(
		source.NewPublicClientWithConns(pageTimeout, spacing, options.Workers), options.UserAgent,
	)
	sitemapClient := source.NewPublicClientWithConns(sitemapTimeout, 0, 1)
	seeder := catalogsvc.NewSeeder(sitemapClient, store, catalogsvc.SeederSettings{
		BaseURL:         options.BaseURL,
		UserAgent:       options.UserAgent,
		PriorityVendors: options.vendors(),
		SeedLimit:       options.SeedLimit,
		Force:           options.Reseed,
		Logger:          log,
	})

	// Seeding and crawling share one service: the group stops everything when any service returns, and Crawl
	// only returns once the context ends, including while it is paused after a burst of failures.
	service := runtime.ServiceFunc(func(ctx context.Context) error {
		report, seedErr := seeder.Run(ctx)
		if seedErr != nil && ctx.Err() == nil {
			log.WarnContext(ctx, "seeding catalog queue", slog.Any("error", seedErr))
		}
		log.InfoContext(ctx, "catalog seeding finished",
			slog.Int("files", report.Files), slog.Int("skipped", report.Skipped), slog.Int("inserted", report.Inserted))

		return crawler.Crawl(ctx, manager.CrawlSettings{
			Fetcher:         fetcher,
			PageTimeout:     pageTimeout,
			Workers:         options.Workers,
			MaxFailureRatio: options.MaxFailureRatio,
			Pause:           options.FailurePause,
			SkipRaw:         !options.StoreRaw,
			Logger:          log,
		})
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
	if err = process.Run(ctx); err != nil {
		return fmt.Errorf("running catalog crawler: %w", err)
	}

	return nil
}
