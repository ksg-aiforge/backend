package agent

import (
	"log/slog"
	"testing"

	"github.com/stretchr/testify/require"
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
