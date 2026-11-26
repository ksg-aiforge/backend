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
	flags.Register(command.Flags())

	return command
}

func run(ctx context.Context, config *Config, log *slog.Logger) error {
	if _, err := s3.New(config.S3); err != nil {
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

	group, err := runtime.NewGroup(
		runtime.Logger[runtime.Group](log),
		runtime.Services[runtime.Group](
			health.NewServer(config.Health, log, db.DB),
			metricserver.NewServer(config.Metrics, log, registry),
		),
	)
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
