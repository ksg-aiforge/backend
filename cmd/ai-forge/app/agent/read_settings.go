package agent

import (
	"errors"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/matching"
)

func TenderReadSettings(config *Config) (entities.ProcurementFixtureSettings, error) {
	if config == nil {
		return entities.ProcurementFixtureSettings{}, errors.New("config is required")
	}
	explicit := entities.ProcurementFixtureSettings{
		QualificationVersion: config.ReadAPI.QualificationVersion,
		Index:                config.ReadAPI.Index,
		MatchingPipeline:     config.ReadAPI.MatchingPipeline,
	}
	set := 0
	for _, value := range []string{explicit.QualificationVersion, explicit.Index, explicit.MatchingPipeline} {
		if value != "" {
			set++
		}
	}
	if set != 0 {
		if set != 3 {
			return entities.ProcurementFixtureSettings{}, errors.New("readAPI settings must be complete")
		}
		return explicit, nil
	}
	if config.Search == nil {
		if config.API != nil && config.API.RequireVersionSettings {
			return entities.ProcurementFixtureSettings{}, errors.New("tender read version settings are required")
		}
		return entities.ProcurementFixtureSettings{}, nil
	}
	stages, err := matchingStageSettings(config, false)
	if err != nil {
		return entities.ProcurementFixtureSettings{}, err
	}
	modelVersion, err := matching.PipelineVersion(stages)
	if err != nil {
		return entities.ProcurementFixtureSettings{}, err
	}
	versions, err := matchingVersions(config, modelVersion)
	if err != nil {
		return entities.ProcurementFixtureSettings{}, err
	}
	return entities.ProcurementFixtureSettings{
		QualificationVersion: versions.Qualification,
		Index:                versions.Index,
		MatchingPipeline:     versions.Pipeline,
	}, nil
}
