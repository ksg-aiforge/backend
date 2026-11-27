package agent

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"time"

	"github.com/spf13/cobra"

	"git.limits.run/ksg/ai_forge/backend/entities"
	manager "git.limits.run/ksg/ai_forge/backend/manager/procurement"
	"git.limits.run/ksg/ai_forge/backend/pkg/cockroach"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/matching"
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
			stages, err := matchingStageSettings(config, false)
			if err != nil {
				return err
			}
			modelVersion, err := matching.PipelineVersion(stages)
			if err != nil {
				return err
			}
			versions, err := matchingVersions(config, modelVersion)
			if err != nil {
				return err
			}
			log := slog.New(slog.NewJSONHandler(io.Discard, nil))
			db, err := cockroach.New(cmd.Context(), config.Cockroach, log)
			if err != nil {
				return err
			}
			defer func() { _ = db.Close() }()

			exporter := manager.NewFixtureExporter(storage.New(log, db), entities.ProcurementFixtureSettings{
				QualificationVersion: versions.Qualification,
				Index:                versions.Index,
				MatchingPipeline:     versions.Pipeline,
			})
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
