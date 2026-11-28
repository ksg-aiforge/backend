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
	PrepareTenderListProjection(context.Context, entities.ProcurementFixtureSettings, bool, bool) (bool, error)
	ListTenderStateKeys(context.Context, entities.ProcurementKey, int) ([]entities.ProcurementKey, error)
	RebuildTenderListProjection(context.Context, entities.ProcurementKey) error
	RebuildTenderState(context.Context, entities.ProcurementKey, entities.ProcurementFixtureSettings) error
	CompleteTenderListProjection(context.Context, entities.ProcurementFixtureSettings) error
	RefreshTenderProducts(context.Context, string) error
}

func NewTenderStateReconcileCommand() *cobra.Command {
	flags := NewFlags()
	force := false
	full := false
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
				cmd.Context(), storage.New(log, database), settings, tenderStateBatchSize, force, full,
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
	command.Flags().BoolVar(&full, "full", false, "rebuild legacy base tender state before list projection")
	return command
}

//nolint:gocognit // One loop supports queue-only and explicit pre-projection legacy repair.
func reconcileTenderStates(
	ctx context.Context,
	store tenderStateReconciler,
	settings entities.ProcurementFixtureSettings,
	batchSize int,
	force bool,
	full bool,
) (int, error) {

	if batchSize <= 0 {
		return 0, errors.New("tender state batch size must be positive")
	}
	needed, err := store.PrepareTenderListProjection(ctx, settings, force && !full, full)
	if err != nil {
		return 0, fmt.Errorf("preparing tender list projection: %w", err)
	}
	if !needed {
		if err = store.RefreshTenderProducts(ctx, settings.Index); err != nil {
			return 0, fmt.Errorf("refreshing tender product projection: %w", err)
		}
		return 0, nil
	}
	cursor := entities.ProcurementKey{}
	count := 0
	for {
		keys, listErr := store.ListTenderStateKeys(ctx, cursor, batchSize)
		if listErr != nil {
			return count, listErr
		}
		for _, key := range keys {
			if full {
				err = store.RebuildTenderState(ctx, key, settings)
			} else {
				err = store.RebuildTenderListProjection(ctx, key)
			}
			if err != nil {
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
