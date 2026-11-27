package catalog

import (
	"errors"
	"fmt"
	"time"

	"git.limits.run/ksg/ai_forge/backend/storage/meilisearch"

	"git.limits.run/ksg/ai_forge/backend/cmd/ai-forge/app/agent"
	"git.limits.run/ksg/ai_forge/backend/pkg/cockroach"
	"git.limits.run/ksg/ai_forge/backend/pkg/health"
	"git.limits.run/ksg/ai_forge/backend/pkg/metricserver"
	"git.limits.run/ksg/ai_forge/backend/pkg/s3"
)

// config is the part of the shared agent YAML the catalog commands read; procurement sections are ignored.
type config struct {
	Procurement struct {
		MatchingWorkers int `yaml:"matchingWorkers"`
	} `yaml:"procurement"`
	Search    *meilisearch.Config      `yaml:"meilisearch"`
	Cockroach *cockroach.Config        `yaml:"cockroach"`
	S3        *s3.Config               `yaml:"s3"`
	Health    *health.HTTPConfig       `yaml:"health"`
	Metrics   *metricserver.HTTPConfig `yaml:"metrics"`
}

func loadConfig(path string) (*config, error) {
	node, err := agent.ReadConfigNode(path)
	if err != nil {
		return nil, fmt.Errorf("reading catalog config: %w", err)
	}

	var result config
	if err = node.Decode(&result); err != nil {
		return nil, fmt.Errorf("decoding catalog config: %w", err)
	}
	if result.Cockroach == nil {
		return nil, errors.New("cockroach config is required")
	}
	if result.Cockroach.StatementTimeout <= 0 {
		result.Cockroach.StatementTimeout = 60 * time.Second
	}
	if result.Health == nil {
		result.Health = &health.HTTPConfig{}
	}
	if result.Metrics == nil {
		result.Metrics = &metricserver.HTTPConfig{}
	}
	if result.Health.Address == "" {
		result.Health.Address = ":8081"
	}
	if result.Metrics.Address == "" {
		result.Metrics.Address = ":9090"
	}
	if result.Health.ReadTimeout == 0 {
		result.Health.ReadTimeout = 5 * time.Second
	}
	if result.Metrics.ReadTimeout == 0 {
		result.Metrics.ReadTimeout = 5 * time.Second
	}

	return &result, nil
}
