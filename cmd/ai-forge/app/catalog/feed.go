package catalog

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"github.com/spf13/cobra"

	"git.limits.run/ksg/ai_forge/backend/cmd/ai-forge/app/agent"
	manager "git.limits.run/ksg/ai_forge/backend/manager/catalog"
	"git.limits.run/ksg/ai_forge/backend/pkg/cockroach"
	"git.limits.run/ksg/ai_forge/backend/pkg/s3"
	cockroachStorage "git.limits.run/ksg/ai_forge/backend/storage/cockroach"
	s3Storage "git.limits.run/ksg/ai_forge/backend/storage/s3"
)

func newFeedCommand(flags *agent.Flags) *cobra.Command {
	var options manager.FeedOptions
	command := &cobra.Command{
		Use:   "feed",
		Short: "Build the catalog feed once and publish it to object storage",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if options.Limit < 0 {
				return errors.New("limit cannot be negative")
			}
			config, err := loadConfig(flags.Config)
			if err != nil {
				return err
			}
			client, err := s3.New(config.S3)
			if err != nil {
				return fmt.Errorf("initializing object storage: %w", err)
			}

			ctx := cmd.Context()
			// Logs go to stderr so that stdout carries only the report JSON.
			log := slog.New(slog.NewJSONHandler(cmd.ErrOrStderr(), nil))
			db, err := cockroach.New(ctx, config.Cockroach, log)
			if err != nil {
				return fmt.Errorf("connecting to storage: %w", err)
			}
			defer func() { _ = db.Close() }()

			builder := manager.NewFeedBuilder(cockroachStorage.New(log, db), s3Storage.New(client), log)
			result, err := builder.Build(ctx, options)
			if err != nil {
				return fmt.Errorf("building catalog feed: %w", err)
			}
			log.InfoContext(ctx, "catalog feed published",
				slog.String("key", result.Key), slog.Int64("bytes", result.Size))

			encoded, err := json.MarshalIndent(result.Report, "", "  ")
			if err != nil {
				return fmt.Errorf("encoding feed report: %w", err)
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), string(encoded))
			if err != nil {
				return fmt.Errorf("writing feed report: %w", err)
			}

			return nil
		},
	}
	command.Flags().BoolVar(&options.IncludeUnpriced, "include-unpriced", false, "include products without a price")
	command.Flags().BoolVar(&options.PublishLatest, "publish-latest", false,
		"also overwrite latest.xml and latest.sha256 (ignored with --limit or --include-unpriced)")
	command.Flags().IntVar(&options.Limit, "limit", 0, "read at most this many products (0 means all)")

	return command
}
