package initial

import (
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/spf13/cobra"

	"git.limits.run/ksg/ai_forge/backend/cmd/ai-forge/app/agent"
	"git.limits.run/ksg/ai_forge/backend/pkg/cockroach"
	storage "git.limits.run/ksg/ai_forge/backend/storage/cockroach"
)

func NewCommand(version string) *cobra.Command {
	flags := agent.NewFlags()
	command := &cobra.Command{
		Use:   "init",
		Short: "Apply CockroachDB migrations",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			node, err := agent.ReadConfigNode(flags.Config)
			if err != nil {
				return fmt.Errorf("reading migration config: %w", err)
			}

			var config struct {
				Cockroach *cockroach.Config `yaml:"cockroach"`
			}
			if err = node.Decode(&config); err != nil {
				return fmt.Errorf("decoding migration config: %w", err)
			}
			if config.Cockroach == nil {
				return errors.New("cockroach config is required")
			}
			if config.Cockroach.StatementTimeout <= 0 {
				config.Cockroach.StatementTimeout = 60 * time.Second
			}
			if config.Cockroach.MigrationsPath == "" {
				config.Cockroach.MigrationsPath = "migrations"
			}

			log := flags.Logger()
			ctx := cmd.Context()
			log.InfoContext(ctx, "starting migrations", slog.String("version", version))

			db, err := cockroach.New(ctx, config.Cockroach, log)
			if err != nil {
				return fmt.Errorf("connecting for migrations: %w", err)
			}
			defer func() { _ = db.Close() }()

			err = cockroach.Migrate(storage.EmbedFS, db.DB, config.Cockroach.MigrationsPath, config.Cockroach.Database)
			if err != nil {
				return fmt.Errorf("initializing storage: %w", err)
			}

			log.InfoContext(ctx, "migrations complete")

			return nil
		},
	}
	flags.Register(command.Flags())

	return command
}
