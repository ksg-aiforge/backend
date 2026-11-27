package agent

import (
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/spf13/cobra"

	manager "git.limits.run/ksg/ai_forge/backend/manager/procurement"
	"git.limits.run/ksg/ai_forge/backend/pkg/cockroach"
	storage "git.limits.run/ksg/ai_forge/backend/storage/cockroach"
)

func NewFixtureExportCommand() *cobra.Command {
	flags := NewFlags()
	var limit int
	command := &cobra.Command{
		Use:   "export-fixtures",
		Short: "Export current qualified procurements as frontend fixtures",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if limit <= 0 {
				return errors.New("limit must be positive")
			}
			config, err := LoadConfig(flags.Config)
			if err != nil {
				return err
			}
			if config.Cockroach == nil {
				return errors.New("cockroach config is required")
			}
			settings, err := TenderReadSettings(config)
			if err != nil {
				return err
			}
			log := slog.New(slog.DiscardHandler)
			db, err := cockroach.New(cmd.Context(), config.Cockroach, log)
			if err != nil {
				return err
			}
			defer func() { _ = db.Close() }()

			exporter := manager.NewFixtureExporter(
				storage.New(log, db),
				settings,
			)
			fixtures, err := exporter.Export(cmd.Context(), time.Now().UTC(), limit)
			if err != nil {
				return err
			}
			return json.NewEncoder(cmd.OutOrStdout()).Encode(fixtures)
		},
	}
	flags.Register(command.Flags())
	command.Flags().IntVar(&limit, "limit", 50, "maximum number of admission units to export")
	return command
}
