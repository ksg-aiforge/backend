package agent

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/spf13/cobra"

	"git.limits.run/ksg/ai_forge/backend/pkg/cockroach"
	"git.limits.run/ksg/ai_forge/backend/pkg/health"
	"git.limits.run/ksg/ai_forge/backend/pkg/metricserver"
	"git.limits.run/ksg/ai_forge/backend/pkg/runtime"
	"git.limits.run/ksg/ai_forge/backend/pkg/s3"
	cockroachStorage "git.limits.run/ksg/ai_forge/backend/storage/cockroach"
	s3Storage "git.limits.run/ksg/ai_forge/backend/storage/s3"
)

func NewCommand(version string) *cobra.Command {
	flags := NewFlags()
	command := &cobra.Command{
		Use:   "agent",
		Short: "Run the procurement agent",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			config, err := LoadConfig(flags.Config)
			if err != nil {
				return err
			}

			log := flags.Logger()
			log.InfoContext(cmd.Context(), "starting procurement agent", slog.String("version", version))

			return run(cmd.Context(), config, log)
		},
	}
	flags.Register(command.PersistentFlags())
	command.AddCommand(matchingResultCommand(&flags), evaluateMatchingCommand())

	return command
}

func run(ctx context.Context, config *Config, log *slog.Logger) error {
	if err := validateSources(config.Procurement); err != nil {
		return fmt.Errorf("validating procurement sources: %w", err)
	}
	client, err := s3.New(config.S3)
	if err != nil {
		return fmt.Errorf("initializing object storage: %w", err)
	}

	db, err := cockroach.New(ctx, config.Cockroach, log)
	if err != nil {
		return fmt.Errorf("initializing transactional storage: %w", err)
	}
	defer func() { _ = db.Close() }()

	registry := prometheus.NewRegistry()
	registry.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
	)

	store := cockroachStorage.New(log, db)
	services, err := procurementServices(
		config.Procurement,
		log,
		store,
		s3Storage.New(client),
		client,
		registry,
	)
	if err != nil {
		return fmt.Errorf("assembling procurement services: %w", err)
	}
	qualification, closeModel, err := qualificationServices(config, log, store, client)
	if err != nil {
		return fmt.Errorf("assembling procurement qualification services: %w", err)
	}
	if closeModel != nil {
		defer closeModel()
	}
	services = append(services, qualification...)
	matching, closeMatching, err := matchingServices(config, log, store, client)
	if err != nil {
		return fmt.Errorf("assembling matching services: %w", err)
	}
	if closeMatching != nil {
		defer closeMatching()
	}
	services = append(services, matching...)
	services = append(services,
		health.NewServer(config.Health, log, db.DB),
		metricserver.NewServer(config.Metrics, log, registry),
	)
	group, err := runtime.NewGroup(runtime.Logger[runtime.Group](log), runtime.Services[runtime.Group](services...))
	if err != nil {
		return fmt.Errorf("assembling agent services: %w", err)
	}

	process, err := runtime.NewRuntime(runtime.Logger[runtime.Runtime](log), group)
	if err != nil {
		return fmt.Errorf("assembling agent runtime: %w", err)
	}

	if err = process.Run(ctx); err != nil {
		return fmt.Errorf("running procurement agent: %w", err)
	}

	return nil
}
