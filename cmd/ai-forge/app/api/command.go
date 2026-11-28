package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/spf13/cobra"
	"golang.org/x/net/http2"
	"golang.org/x/net/http2/h2c"
	"google.golang.org/grpc"

	procurementv1 "git.limits.run/ksg/ai_forge/backend/gen/procurement/v1"
	manager "git.limits.run/ksg/ai_forge/backend/manager/procurement"
	"git.limits.run/ksg/ai_forge/backend/pkg/cockroach"
	"git.limits.run/ksg/ai_forge/backend/pkg/health"
	"git.limits.run/ksg/ai_forge/backend/pkg/metricserver"
	appRuntime "git.limits.run/ksg/ai_forge/backend/pkg/runtime"
	"git.limits.run/ksg/ai_forge/backend/pkg/s3"
	transport "git.limits.run/ksg/ai_forge/backend/server"
	storage "git.limits.run/ksg/ai_forge/backend/storage/cockroach"
	s3Storage "git.limits.run/ksg/ai_forge/backend/storage/s3"

	"git.limits.run/ksg/ai_forge/backend/cmd/ai-forge/app/agent"
)

func NewCommand(version string) *cobra.Command {
	flags := agent.NewFlags()
	command := &cobra.Command{
		Use:   "api",
		Short: "Serve the tender read API",
		Args:  cobra.NoArgs,
		RunE: func(command *cobra.Command, _ []string) error {
			config, err := agent.LoadConfig(flags.Config)
			if err != nil {
				return err
			}
			if config.Cockroach == nil {
				return errors.New("cockroach config is required")
			}
			log := flags.Logger()
			log.InfoContext(command.Context(), "starting tender API", slog.String("version", version))
			return run(command.Context(), config, log)
		},
	}
	flags.Register(command.Flags())
	return command
}

func run(ctx context.Context, config *agent.Config, log *slog.Logger) error {
	settings, err := agent.TenderReadSettings(config)
	if err != nil {
		return fmt.Errorf("loading tender read settings: %w", err)
	}
	var objects transport.TenderObjectReader
	if config.S3 != nil {
		objects, err = tenderObjectReader(config.S3)
		if err != nil {
			return err
		}
	}
	database, err := cockroach.New(ctx, config.Cockroach, log)
	if err != nil {
		return fmt.Errorf("initializing transactional storage: %w", err)
	}
	defer func() { _ = database.Close() }()

	registry := prometheus.NewRegistry()
	registry.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
	)
	store := storage.New(log, database)
	log.InfoContext(ctx, "reconciling legacy tender analysis state")
	if err = reconcileLegacyTenderAnalysis(ctx, store, settings.QualificationVersion); err != nil {
		return err
	}
	log.InfoContext(ctx, "legacy tender analysis state reconciled")
	reader := manager.NewTenderReadManager(store, settings)
	service := transport.NewTenderServer(reader, objects, nil)
	grpcServer := grpc.NewServer(
		grpc.MaxRecvMsgSize(config.API.MaxReceiveBytes),
		grpc.MaxSendMsgSize(config.API.MaxSendBytes),
	)
	procurementv1.RegisterTenderAPIServer(grpcServer, service)
	handler, err := transport.NewHandler(
		ctx,
		service,
		grpcServer,
		config.API.AllowedOrigins,
		config.API.DefaultUserName,
	)
	if err != nil {
		return fmt.Errorf("assembling API gateway: %w", err)
	}
	httpServer := &http.Server{
		Addr:              config.API.Address,
		Handler:           h2c.NewHandler(handler, &http2.Server{}),
		ReadTimeout:       config.API.ReadTimeout,
		ReadHeaderTimeout: config.API.ReadTimeout,
		WriteTimeout:      config.API.WriteTimeout,
		IdleTimeout:       config.API.IdleTimeout,
	}
	apiService := appRuntime.ServiceFunc(func(runCtx context.Context) error {
		log.InfoContext(runCtx, "starting tender API listener", slog.String("address", httpServer.Addr))
		defer grpcServer.Stop()
		return appRuntime.ServeHTTP(runCtx, httpServer)
	})
	group, err := appRuntime.NewGroup(
		appRuntime.Logger[appRuntime.Group](log),
		appRuntime.Services[appRuntime.Group](
			apiService,
			health.NewServer(config.Health, log, database.DB),
			metricserver.NewServer(config.Metrics, log, registry),
		),
	)
	if err != nil {
		return fmt.Errorf("assembling API services: %w", err)
	}
	process, err := appRuntime.NewRuntime(
		appRuntime.Logger[appRuntime.Runtime](log),
		appRuntime.Services[appRuntime.Runtime](group),
	)
	if err != nil {
		return fmt.Errorf("assembling API runtime: %w", err)
	}
	if err = process.Run(ctx); err != nil {
		return fmt.Errorf("running tender API: %w", err)
	}
	return nil
}

func tenderObjectReader(config *s3.Config) (transport.TenderObjectReader, error) {
	if config.AccessKeyIDFile == "" || config.SecretAccessKeyFile == "" {
		return nil, errors.New("tender file storage requires S3 reader credential files")
	}
	client, err := s3.New(config)
	if err != nil {
		return nil, fmt.Errorf("configuring tender file storage: %w", err)
	}
	return s3Storage.NewProcurementReader(client), nil
}

type legacyTenderAnalysisReconciler interface {
	ReconcileLegacyTenderAnalysis(context.Context, string, int) (int, bool, error)
}

func reconcileLegacyTenderAnalysis(
	ctx context.Context,
	store legacyTenderAnalysisReconciler,
	qualificationVersion string,
) error {

	const batchSize = 100
	for {
		processed, remaining, err := store.ReconcileLegacyTenderAnalysis(ctx, qualificationVersion, batchSize)
		if err != nil {
			return fmt.Errorf("reconciling legacy tender analysis state: %w", err)
		}
		if !remaining {
			return nil
		}
		if processed != 0 {
			continue
		}
		timer := time.NewTimer(100 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return fmt.Errorf("reconciling legacy tender analysis state: %w", ctx.Err())
		case <-timer.C:
		}
	}
}
