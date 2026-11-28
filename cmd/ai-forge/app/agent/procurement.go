package agent

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/manager/procurement"
	"git.limits.run/ksg/ai_forge/backend/pkg/runtime"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/attachmentpdf"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source/b2bcenter"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source/bidzaar"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source/clickmarket"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source/fabrikant"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source/mosreg"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source/roseltorg"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source/rts"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source/sberb2b"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source/tektorg"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/worker"
	"git.limits.run/ksg/ai_forge/backend/storage"
)

func procurementServices(
	config ProcurementConfig,
	log *slog.Logger,
	db storage.Procurement,
	objects procurement.ObjectStorage,
	pdfSource attachmentpdf.Source,
	registry *prometheus.Registry,
) ([]runtime.Service, error) {

	settings := make(map[string]procurement.Settings, len(config.Sources))
	for _, item := range config.Sources {
		connector, err := newSource(item)
		if err != nil {
			return nil, err
		}
		settings[item.ID] = procurement.Settings{
			Connector: connector, Overlap: item.Overlap,
			RefreshInterval: item.RefreshInterval, ReconcileInterval: item.ReconcileInterval,
		}
	}
	if len(settings) == 0 && config.AttachmentPDFWorkers == 0 {
		return nil, nil
	}

	manager := procurement.New(db, objects, settings)
	manager.SetMetrics(procurement.NewMetrics(registry))
	if config.AttachmentPDFWorkers > 0 {
		if config.Qualification == nil {
			return nil, errors.New("procurement.qualification.converterUrl is required for attachment PDFs")
		}
		endpoint, err := qualificationURL(config.Qualification.ConverterURL)
		if err != nil {
			return nil, fmt.Errorf("configuring attachment PDF converter: %w", err)
		}
		manager.SetAttachmentPDFRenderer(attachmentpdf.New(
			converterHTTPClient(attachmentpdf.AttemptTimeout), endpoint, pdfSource, objects,
		))
	}
	services := procurementWorkers(config, manager, log)
	if config.AttachmentPDFWorkers > 0 {
		services = append(services, worker.NewScheduler(log, "enqueuing saved attachment PDFs",
			manager.ScheduleAttachmentPDFs, time.Minute))
	}
	services = append(
		services,
		worker.NewScheduler(log, "collecting procurement metrics", manager.CollectMetrics, 30*time.Second),
	)
	for _, item := range config.Sources {
		schedule := func(ctx context.Context) error { return manager.ScheduleDue(ctx, item.ID) }
		services = append(
			services,
			worker.NewScheduler(log, "scheduling procurement card refresh", schedule, time.Minute),
		)
		backoff := worker.NewPollBackoff(item.ID, item.DiscoveryInterval)
		services = append(services, worker.NewPoller(
			manager, log, backoff, entities.ProcurementPollIncremental, item.DiscoveryInterval,
		))
		if settings[item.ID].Connector.Capabilities().UnorderedPublication {
			services = append(services, worker.NewPoller(
				manager, log, backoff, entities.ProcurementPollReconcile, min(item.ReconcileInterval, 15*time.Minute),
			))
		}
	}

	return services, nil
}

func procurementWorkers(config ProcurementConfig, manager worker.WorkManager, log *slog.Logger) []runtime.Service {
	services := make([]runtime.Service, 0, config.CardWorkers+config.AttachmentWorkers+config.AttachmentPDFWorkers)
	for range config.CardWorkers {
		services = append(services, worker.New(manager, log, entities.ProcurementStageCard))
	}
	for range config.AttachmentWorkers {
		services = append(services, worker.New(manager, log, entities.ProcurementStageAttachment))
	}
	for range config.AttachmentPDFWorkers {
		services = append(services, worker.New(manager, log, entities.ProcurementStageAttachmentPDF))
	}

	return services
}

type connectorDefinition struct {
	endpoint string
	build    func(*http.Client, *url.URL) source.Connector
}

func connector[T source.Connector](endpoint string, build func(*http.Client, *url.URL) T) connectorDefinition {
	return connectorDefinition{
		endpoint: endpoint,
		build: func(client *http.Client, address *url.URL) source.Connector {
			return build(client, address)
		},
	}
}

func configuredSources() map[string]connectorDefinition {
	return map[string]connectorDefinition{
		b2bcenter.ID:   connector(b2bcenter.DefaultURL, b2bcenter.New),
		bidzaar.ID:     connector(bidzaar.DefaultURL, bidzaar.New),
		clickmarket.ID: connector(clickmarket.DefaultURL, clickmarket.New),
		mosreg.ID:      connector(mosreg.DefaultURL, mosreg.New),
		sberb2b.ID:     connector(sberb2b.DefaultURL, sberb2b.New),
		fabrikant.ID:   connector(fabrikant.DefaultURL, fabrikant.New),
		roseltorg.ID:   connector(roseltorg.DefaultURL, roseltorg.New),
		rts.ID:         connector(rts.DefaultURL, rts.New),
		tektorg.ID:     connector(tektorg.DefaultURL, tektorg.New),
	}
}

func validateSources(config ProcurementConfig) error {
	definitions := configuredSources()
	configured := make(map[string]bool, len(config.Sources))
	for _, item := range config.Sources {
		if _, exists := definitions[item.ID]; !exists {
			return fmt.Errorf("unknown procurement source %q", item.ID)
		}
		configured[item.ID] = true
	}

	if config.AllowPartialSources {
		return nil
	}
	for id := range definitions {
		// b2bcenter is optional so existing deployments with the original eight sources keep starting.
		if id != b2bcenter.ID && !configured[id] {
			return errors.New("procurement.sources must include all eight required sources (b2bcenter is optional)")
		}
	}

	return nil
}

func newSource(cfg SourceConfig) (source.Connector, error) {
	definition, ok := configuredSources()[cfg.ID]
	if !ok {
		return nil, fmt.Errorf("unknown procurement source %q", cfg.ID)
	}
	endpoint := cfg.Endpoint
	if endpoint == "" {
		endpoint = definition.endpoint
	}

	parsed, err := parseSourceURL(endpoint)
	if err != nil {
		return nil, fmt.Errorf("configuring source %s: %w", cfg.ID, err)
	}
	return definition.build(source.NewPublicClient(35*time.Second, cfg.RequestSpacing), parsed), nil
}

func parseSourceURL(raw string) (*url.URL, error) {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" || parsed.User != nil ||
		(parsed.Scheme != "http" && parsed.Scheme != httpsScheme) {

		return nil, errors.New("invalid public endpoint")
	}
	return parsed, nil
}
