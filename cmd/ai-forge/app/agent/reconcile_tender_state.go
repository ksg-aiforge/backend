package agent

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/spf13/cobra"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/pkg/cockroach"
	storage "git.limits.run/ksg/ai_forge/backend/storage/cockroach"
)

const tenderStateBatchSize = 100

type tenderStateReconciler interface {
	PrepareTenderListProjection(context.Context, entities.ProcurementFixtureSettings, bool) (bool, error)
	ListTenderStateKeys(context.Context, entities.ProcurementKey, int) ([]entities.ProcurementKey, error)
	RebuildTenderListProjection(context.Context, entities.ProcurementKey) error
	CompleteTenderListProjection(context.Context, entities.ProcurementFixtureSettings) error
}

func NewTenderStateReconcileCommand() *cobra.Command {
	flags := NewFlags()
	force := false
	command := &cobra.Command{
		Use:   "reconcile-tender-state",
		Short: "Rebuild persisted tender read state",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			config, err := LoadConfig(flags.Config)
			if err != nil {
				return err
			}
			if config.Cockroach == nil {
				return errors.New("cockroach config is required")
			}
			settings, err := TenderReadSettings(config)
			if err != nil {
				return fmt.Errorf("loading tender read settings: %w", err)
			}
			if settings.QualificationVersion == "" {
				return errors.New("qualification version is required")
			}
			log := flags.Logger()
			database, err := cockroach.New(cmd.Context(), config.Cockroach, log)
			if err != nil {
				return fmt.Errorf("initializing transactional storage: %w", err)
			}
			defer func() { _ = database.Close() }()

			count, err := reconcileTenderStates(
				cmd.Context(), storage.New(log, database), settings, tenderStateBatchSize, force,
			)
			if err != nil {
				return err
			}
			log.InfoContext(cmd.Context(), "tender state reconciliation complete", slog.Int("tenders", count))
			return nil
		},
	}
	flags.Register(command.Flags())
	command.Flags().BoolVar(&force, "force", false, "rebuild every visible tender state")
	return command
}

func reconcileTenderStates(
	ctx context.Context,
	store tenderStateReconciler,
	settings entities.ProcurementFixtureSettings,
	batchSize int,
	force bool,
) (int, error) {

	if batchSize <= 0 {
		return 0, errors.New("tender state batch size must be positive")
	}
	needed, err := store.PrepareTenderListProjection(ctx, settings, force)
	if err != nil {
		return 0, fmt.Errorf("preparing tender list projection: %w", err)
	}
	if !needed {
		return 0, nil
	}
	cursor := entities.ProcurementKey{}
	count := 0
	for {
		keys, err := store.ListTenderStateKeys(ctx, cursor, batchSize)
		if err != nil {
			return count, err
		}
		for _, key := range keys {
			if err = store.RebuildTenderListProjection(ctx, key); err != nil {
				return count, fmt.Errorf("rebuilding tender state %s/%s: %w", key.Source, key.ExternalID, err)
			}
			cursor = key
			count++
		}
		if len(keys) < batchSize {
			if err = store.CompleteTenderListProjection(ctx, settings); err != nil {
				return count, fmt.Errorf("completing tender list projection: %w", err)
			}
			return count, nil
		}
	}
}
