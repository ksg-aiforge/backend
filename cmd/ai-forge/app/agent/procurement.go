package agent

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/manager/procurement"
	"git.limits.run/ksg/ai_forge/backend/pkg/runtime"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source/bidzaar"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source/clickmarket"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source/mosreg"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source/sberb2b"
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

func newSource(cfg SourceConfig) (source.Connector, error) {
	registry := map[string]connectorDefinition{
		bidzaar.ID:     connector(bidzaar.DefaultURL, bidzaar.New),
		clickmarket.ID: connector(clickmarket.DefaultURL, clickmarket.New),
		mosreg.ID:      connector(mosreg.DefaultURL, mosreg.New),
		sberb2b.ID:     connector(sberb2b.DefaultURL, sberb2b.New),
		tektorg.ID:     connector(tektorg.DefaultURL, tektorg.New),
	}
	definition, ok := registry[cfg.ID]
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
	return definition.build(source.NewPublicClient(35*time.Second), parsed), nil
}

func parseSourceURL(raw string) (*url.URL, error) {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" || parsed.User != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return nil, errors.New("invalid public endpoint")
	}
	return parsed, nil
}
