package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"

	"github.com/spf13/cobra"

	"git.limits.run/ksg/ai_forge/backend/cmd/ai-forge/app/agent"
	manager "git.limits.run/ksg/ai_forge/backend/manager/catalog"
	"git.limits.run/ksg/ai_forge/backend/pkg/cockroach"
	"git.limits.run/ksg/ai_forge/backend/pkg/s3"
	catalogsvc "git.limits.run/ksg/ai_forge/backend/service/catalog"
	cockroachStorage "git.limits.run/ksg/ai_forge/backend/storage/cockroach"
	s3Storage "git.limits.run/ksg/ai_forge/backend/storage/s3"
)

func newImportCommand(flags *agent.Flags, version string) *cobra.Command {
	options := newOptions()
	command := &cobra.Command{
		Use:   "import",
		Short: "Seed and drain the catalog queue once",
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
			ctx := cmd.Context()
			log := flags.Logger()
			log.InfoContext(ctx, "starting catalog import",
				slog.String("version", version), slog.String("seed", options.Seed))
			db, err := cockroach.New(ctx, config.Cockroach, log)
			if err != nil {
				return fmt.Errorf("connecting to catalog storage: %w", err)
			}
			defer func() { _ = db.Close() }()

			store := cockroachStorage.New(log, db)
			work := importWork{counters: store}
			if options.Seed != seedOff {
				work.seed = newSeeder(store, options, log).Run
			}
			if options.Seed != seedOnly {
				var objects manager.ObjectStorage
				if options.StoreRaw {
					client, clientErr := s3.New(config.S3)
					if clientErr != nil {
						return fmt.Errorf("initializing object storage: %w", clientErr)
					}
					objects = s3Storage.New(client)
				}
				crawler := manager.New(store, objects)
				settings := options.crawlSettings(spacing, log)
				work.crawl = func(ctx context.Context) error { return crawler.CrawlOnce(ctx, settings) }
				logResume(ctx, log, store)
			}

			return work.run(ctx, options.Seed, cmd.OutOrStdout())
		},
	}
	options.register(command.Flags())

	return command
}

type importWork struct {
	seed     func(context.Context) (catalogsvc.SeedReport, error)
	crawl    func(context.Context) error
	counters counterSource
}

func (w importWork) run(ctx context.Context, mode string, out io.Writer) error {
	var seed catalogsvc.SeedReport
	if mode != seedOff {
		var err error
		seed, err = w.seed(ctx)
		if err != nil {
			return fmt.Errorf("seeding catalog queue: %w", err)
		}
		if seed.Files == 0 {
			return errors.New("no product sitemap files found")
		}
	}
	if mode != seedOnly {
		if err := w.crawl(ctx); err != nil {
			return fmt.Errorf("draining catalog queue: %w", err)
		}
	}

	counters, err := w.counters.Counters(ctx)
	if err != nil {
		return fmt.Errorf("reading final catalog counters: %w", err)
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	if err = json.NewEncoder(out).Encode(struct {
		statusJSON

		SeededURLs int `json:"seeded_urls"`
	}{SeededURLs: seed.Inserted, statusJSON: newStatusJSON(counters)}); err != nil {
		return fmt.Errorf("writing catalog import report: %w", err)
	}

	return nil
}
