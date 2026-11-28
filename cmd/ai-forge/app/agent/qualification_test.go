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

func TestQualificationSubjectFirstKeepsPipelineVersion(t *testing.T) {
	stage := subjectFirstTestConfig(SubjectFirstConfig{}).LLMStages[qualificationLLMStage]
	want, err := qualification.PipelineVersion(qualification.NeuralSettings{
		Provider: stage.Provider, Model: stage.Model, Reasoning: stage.Reasoning, MaxTokens: stage.MaxTokens,
	})
	require.NoError(t, err)
	for _, subject := range []SubjectFirstConfig{
		{},
		{Percent: 20, Reasoning: "high", MaxTokens: 8192},
	} {
		cfg := subjectFirstTestConfig(subject)
		model, classifier, closeModel, buildErr := qualificationModel(cfg.NeuralProxy, cfg.LLMStages, subject)
		require.NoError(t, buildErr)
		t.Cleanup(closeModel)
		require.Equal(t, want, model.Version())
		require.Equal(t, subject.Percent != 0, classifier != nil)
	}
}

func TestQualificationSubjectFirstBuildsAndValidates(t *testing.T) {
	cfg := subjectFirstTestConfig(SubjectFirstConfig{Percent: 20})
	services, closeModel, err := qualificationServices(cfg, slog.Default(), nil, nil)
	require.NoError(t, err)
	t.Cleanup(closeModel)
	require.Len(t, services, 2)

	_, _, err = qualificationServices(
		subjectFirstTestConfig(SubjectFirstConfig{Percent: 100}), slog.Default(), nil, nil)
	require.ErrorContains(t, err, "subjectFirst.percent")
	_, _, err = qualificationServices(
		subjectFirstTestConfig(SubjectFirstConfig{Percent: 10, Reasoning: "extreme"}), slog.Default(), nil, nil)
	require.ErrorContains(t, err, "subjectFirst.reasoning")
}

func TestQualificationSubjectFirstNeedsAnOpenSourceModelThroughOpenRouter(t *testing.T) {
	cfg := subjectFirstTestConfig(SubjectFirstConfig{Percent: 20})
	stage := cfg.LLMStages[qualificationLLMStage]
	stage.Model = "anthropic/claude-opus"
	cfg.LLMStages[qualificationLLMStage] = stage
	_, _, err := qualificationServices(cfg, slog.Default(), nil, nil)
	require.ErrorContains(t, err, "gpt-oss")

	// Percent 0 builds no classifier, so the common model alone decides what is allowed.
	cfg = subjectFirstTestConfig(SubjectFirstConfig{})
	stage = cfg.LLMStages[qualificationLLMStage]
	stage.Model = "anthropic/claude-opus"
	cfg.LLMStages[qualificationLLMStage] = stage
	_, closeModel, err := qualificationServices(cfg, slog.Default(), nil, nil)
	require.NoError(t, err)
	t.Cleanup(closeModel)
}
