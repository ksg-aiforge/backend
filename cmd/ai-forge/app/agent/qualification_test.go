package agent

import (
	"log/slog"
	"testing"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/service/procurement/qualification"
)

func TestQualificationServicesDisabled(t *testing.T) {
	services, closeModel, err := qualificationServices(&Config{}, slog.Default(), nil, nil)
	require.NoError(t, err)
	require.Empty(t, services)
	require.Nil(t, closeModel)
}

func TestQualificationRequiresConverterConfig(t *testing.T) {
	cfg := &Config{Procurement: ProcurementConfig{QualificationWorkers: 2}}
	_, _, err := qualificationServices(cfg, slog.Default(), nil, nil)
	require.Error(t, err)
}

func TestQualificationRegistersIndependentWorkers(t *testing.T) {
	cfg := &Config{
		Procurement: ProcurementConfig{
			QualificationWorkers: 2,
			Qualification:        &QualificationConfig{ConverterURL: "http://converter.example.invalid"},
		},
		NeuralProxy: &NeuralProxyConfig{Endpoint: "neural-proxy.example.invalid:9090"},
		LLMStages: map[string]LLMStageConfig{
			qualificationLLMStage: {
				Provider:  "openrouter",
				Model:     "openai/gpt-oss-20b",
				Reasoning: "low",
				MaxTokens: 2800,
				Key:       "test-qualification-key",
			},
			"laterStage": {},
		},
	}
	services, closeModel, err := qualificationServices(cfg, slog.Default(), nil, nil)
	require.NoError(t, err)
	t.Cleanup(closeModel)
	require.Len(t, services, 3)
	require.NotSame(t, services[1], services[2])
}

func TestQualificationRequiresProxyAddress(t *testing.T) {
	cfg := &Config{
		Procurement: ProcurementConfig{
			QualificationWorkers: 1,
			Qualification:        &QualificationConfig{ConverterURL: "http://converter.example.invalid"},
		},
		NeuralProxy: &NeuralProxyConfig{Endpoint: "https://neural-proxy.example.invalid"},
		LLMStages:   map[string]LLMStageConfig{qualificationLLMStage: {Key: "test-only"}},
	}
	_, closeModel, err := qualificationServices(cfg, slog.Default(), nil, nil)
	require.ErrorContains(t, err, "neuralProxy.endpoint")
	require.Nil(t, closeModel)
}

func TestQualificationRequiresItsOwnStage(t *testing.T) {
	cfg := &Config{
		Procurement: ProcurementConfig{
			QualificationWorkers: 1,
			Qualification:        &QualificationConfig{ConverterURL: "http://converter.example.invalid"},
		},
		NeuralProxy: &NeuralProxyConfig{Endpoint: "neural-proxy.example.invalid:9090"},
		LLMStages:   map[string]LLMStageConfig{"other": {Provider: "openrouter"}},
	}
	_, closeModel, err := qualificationServices(cfg, slog.Default(), nil, nil)
	require.ErrorContains(t, err, "llmStages.procurementQualification")
	require.Nil(t, closeModel)
}

func TestQualificationRequiresInlineStageKey(t *testing.T) {
	cfg := &Config{
		Procurement: ProcurementConfig{
			QualificationWorkers: 1,
			Qualification:        &QualificationConfig{ConverterURL: "http://converter.example.invalid"},
		},
		NeuralProxy: &NeuralProxyConfig{Endpoint: "neural-proxy.example.invalid:9090"},
		LLMStages: map[string]LLMStageConfig{
			qualificationLLMStage: {Provider: "openrouter", Key: " "},
			"other":               {Key: "test-other-key"},
		},
	}
	_, closeModel, err := qualificationServices(cfg, slog.Default(), nil, nil)
	require.ErrorContains(t, err, "llmStages.procurementQualification.key")
	require.Nil(t, closeModel)
}

func subjectFirstTestConfig(subject SubjectFirstConfig) *Config {
	return &Config{
		Procurement: ProcurementConfig{
			QualificationWorkers: 1,
			Qualification: &QualificationConfig{
				ConverterURL: "http://converter.example.invalid", SubjectFirst: subject,
			},
		},
		NeuralProxy: &NeuralProxyConfig{Endpoint: "neural-proxy.example.invalid:9090"},
		LLMStages: map[string]LLMStageConfig{
			qualificationLLMStage: {
				Provider: "openrouter", Model: "openai/gpt-oss-20b", Reasoning: "low", MaxTokens: 2800,
				Key: "test-qualification-key",
			},
		},
	}
}

func TestQualificationSubjectFirstBuildsAndValidates(t *testing.T) {
	cfg := subjectFirstTestConfig(SubjectFirstConfig{})
	services, closeModel, err := qualificationServices(cfg, slog.Default(), nil, nil)
	require.NoError(t, err)
	t.Cleanup(closeModel)
	require.Len(t, services, 2)

	_, _, err = qualificationServices(
		subjectFirstTestConfig(SubjectFirstConfig{Reasoning: "extreme"}), slog.Default(), nil, nil)
	require.ErrorContains(t, err, "subjectFirst.reasoning")

	percent := 20
	_, _, err = qualificationServices(
		subjectFirstTestConfig(SubjectFirstConfig{Percent: &percent}), slog.Default(), nil, nil)
	require.ErrorContains(t, err, "percent removed in rules-v9")
}

func TestQualificationCascadeNeedsAnOpenSourceModelThroughOpenRouter(t *testing.T) {
	cfg := subjectFirstTestConfig(SubjectFirstConfig{})
	stage := cfg.LLMStages[qualificationLLMStage]
	stage.Model = "anthropic/claude-opus"
	cfg.LLMStages[qualificationLLMStage] = stage
	_, _, err := qualificationServices(cfg, slog.Default(), nil, nil)
	require.ErrorContains(t, err, "gpt-oss")

	// Switched off, the common model alone decides what is allowed.
	disabled := false
	cfg = subjectFirstTestConfig(SubjectFirstConfig{Enabled: &disabled})
	stage = cfg.LLMStages[qualificationLLMStage]
	stage.Model = "anthropic/claude-opus"
	cfg.LLMStages[qualificationLLMStage] = stage
	_, closeModel, err := qualificationServices(cfg, slog.Default(), nil, nil)
	require.NoError(t, err)
	t.Cleanup(closeModel)
}

func TestQualificationSecondStageBuildsOnlyWhenEnabledThroughOpenRouter(t *testing.T) {
	build := func(subject SubjectFirstConfig, mutate func(*LLMStageConfig)) (*qualification.SubjectVerifier, error) {
		cfg := subjectFirstTestConfig(subject)
		stage := cfg.LLMStages[qualificationLLMStage]
		if mutate != nil {
			mutate(&stage)
			cfg.LLMStages[qualificationLLMStage] = stage
		}
		require.NoError(t, subject.applyDefaults())
		_, _, second, closeModel, err := qualificationModel(cfg.NeuralProxy, cfg.LLMStages, subject)
		if closeModel != nil {
			t.Cleanup(closeModel)
		}
		return second, err
	}
	second, err := build(SubjectFirstConfig{}, nil)
	require.NoError(t, err)
	require.Nil(t, second)

	enabled := SecondStageConfig{Enabled: true, Model: "deepseek/deepseek-v4-flash"}
	second, err = build(SubjectFirstConfig{SecondStage: enabled}, nil)
	require.NoError(t, err)
	require.NotNil(t, second)
	require.Equal(t, "deepseek/deepseek-v4-flash", second.Info().Model)
	require.Equal(t, "low", second.Info().Reasoning)

	// the cascade switched off builds neither stage
	disabled := false
	second, err = build(SubjectFirstConfig{Enabled: &disabled}, nil)
	require.NoError(t, err)
	require.Nil(t, second)

	// the provider of the stage must be openrouter
	_, err = build(SubjectFirstConfig{SecondStage: enabled},
		func(stage *LLMStageConfig) { stage.Provider = "anthropic" })
	require.Error(t, err)

	services, closeModel, err := qualificationServices(subjectFirstTestConfig(SubjectFirstConfig{
		SecondStage: SecondStageConfig{Enabled: true, Model: "openai/gpt-oss-120b", Reasoning: "low"},
	}), slog.Default(), nil, nil)
	require.NoError(t, err)
	t.Cleanup(closeModel)
	require.Len(t, services, 2)
}
