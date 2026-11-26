package agent

import (
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"time"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/manager/procurement"
	"git.limits.run/ksg/ai_forge/backend/pkg/runtime"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source/tektorg"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/worker"
	"git.limits.run/ksg/ai_forge/backend/storage"
)

func procurementServices(
	config ProcurementConfig, log *slog.Logger, db storage.Procurement, objects procurement.ObjectStorage,
) ([]runtime.Service, error) {

	settings := make(map[string]procurement.Settings, len(config.Sources))
	for _, item := range config.Sources {
		connector, err := newSource(item)
		if err != nil {
			return nil, err
		}
		settings[item.ID] = procurement.Settings{
			Connector: connector, Overlap: item.Overlap, RefreshInterval: item.RefreshInterval,
		}
	}
	if len(settings) == 0 {
		return nil, nil
	}

	manager := procurement.New(db, objects, settings)
	services := []runtime.Service{
		worker.New(manager, log, entities.ProcurementStageCard),
		worker.New(manager, log, entities.ProcurementStageAttachment),
	}
	for _, item := range config.Sources {
		services = append(services, worker.NewPoller(
			manager, log, item.ID, entities.ProcurementPollIncremental, item.DiscoveryInterval,
		))
		if !settings[item.ID].Connector.Capabilities().UpdatesKnownRecords {
			services = append(services, worker.NewPoller(
				manager, log, item.ID, entities.ProcurementPollReconcile, item.ReconcileInterval,
			))
		}
	}

	return services, nil
}

func newSource(cfg SourceConfig) (source.Connector, error) {
	switch cfg.ID {
	case tektorg.ID:
		endpoint := cfg.Endpoint
		if endpoint == "" {
			endpoint = tektorg.DefaultURL
		}
		parsed, err := parseSourceURL(endpoint)
		if err != nil {
			return nil, fmt.Errorf("configuring source %s: %w", cfg.ID, err)
		}

		return tektorg.New(source.NewPublicClient(35*time.Second), parsed), nil
	default:
		return nil, fmt.Errorf("unknown procurement source %q", cfg.ID)
	}
}

func parseSourceURL(raw string) (*url.URL, error) {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" || parsed.User != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return nil, errors.New("invalid public endpoint")
	}
	return parsed, nil
}
