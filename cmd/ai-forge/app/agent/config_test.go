package agent

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestDecodeConfigNodeProcurementDefaults(t *testing.T) {
	var document yaml.Node
	require.NoError(t, yaml.Unmarshal([]byte("procurement: {}"), &document))

	config, err := DecodeConfigNode(document.Content[0])
	require.NoError(t, err)
	require.Equal(t, 15*time.Minute, config.Procurement.DiscoveryInterval)
	require.Equal(t, time.Hour, config.Procurement.RefreshInterval)
	require.Equal(t, 24*time.Hour, config.Procurement.ReconcileInterval)
	require.Equal(t, time.Hour, config.Procurement.Overlap)
}

func TestConfigRejectsInvalidSource(t *testing.T) {
	for name, input := range map[string]string{
		"duplicate ID": "procurement: {sources: [{id: tektorg}, {id: tektorg}]}",
		"bad interval": "procurement: {sources: [{id: tektorg, discoveryInterval: -1s}]}",
	} {
		t.Run(name, func(t *testing.T) {
			var document yaml.Node
			require.NoError(t, yaml.Unmarshal([]byte(input), &document))

			_, err := DecodeConfigNode(document.Content[0])
			require.Error(t, err)
		})
	}
}

func TestDecodeSharedNeuralProxyAndStageSettings(t *testing.T) {
	var doc yaml.Node
	require.NoError(t, yaml.Unmarshal([]byte(`
neuralProxy:
  endpoint: shared-proxy.example.invalid:9090
  callTimeout: 30s
llmStages:
  procurementQualification:
    provider: openrouter
    model: openai/gpt-oss-20b
    reasoning: low
    maxTokens: 2800
    key: test-qualification-key
  reportGeneration:
    provider: anthropic
    model: report-model
    key: test-report-key
procurement:
  qualificationWorkers: 0
`), &doc))

	cfg, err := DecodeConfigNode(doc.Content[0])
	require.NoError(t, err)
	require.Equal(t, "shared-proxy.example.invalid:9090", cfg.NeuralProxy.Endpoint)
	require.Equal(t, 30*time.Second, cfg.NeuralProxy.CallTimeout)
	require.Equal(t, LLMStageConfig{
		Provider: "openrouter", Model: "openai/gpt-oss-20b", Reasoning: "low", MaxTokens: 2800,
		Key: "test-qualification-key",
	}, cfg.LLMStages[qualificationLLMStage])
	require.Equal(t, "anthropic", cfg.LLMStages["reportGeneration"].Provider)
	require.Equal(t, "report-model", cfg.LLMStages["reportGeneration"].Model)
	require.Equal(t, "test-report-key", cfg.LLMStages["reportGeneration"].Key)
}

func TestSubjectFirstConfigDefaultsAndValidation(t *testing.T) {
	decode := func(input string) (*Config, error) {
		var document yaml.Node
		require.NoError(t, yaml.Unmarshal([]byte(input), &document))
		return DecodeConfigNode(document.Content[0])
	}
	config, err := decode("procurement: {qualification: {converterUrl: 'http://c.invalid'}}")
	require.NoError(t, err)
	require.Equal(t, SubjectFirstConfig{Percent: 0, Reasoning: "low", MaxTokens: 2800},
		config.Procurement.Qualification.SubjectFirst)

	config, err = decode("procurement: {qualification: {subjectFirst: {percent: 20, reasoning: high}}}")
	require.NoError(t, err)
	require.Equal(t, SubjectFirstConfig{Percent: 20, Reasoning: "high", MaxTokens: 8192},
		config.Procurement.Qualification.SubjectFirst)

	config, err = decode("procurement: {qualification: {subjectFirst: {percent: 99}}}")
	require.NoError(t, err)
	require.Equal(t, 99, config.Procurement.Qualification.SubjectFirst.Percent)

	config, err = decode(
		"procurement: {qualification: {subjectFirst: {percent: 5, reasoning: medium, maxTokens: 4000}}}")
	require.NoError(t, err)
	require.Equal(t, SubjectFirstConfig{Percent: 5, Reasoning: "medium", MaxTokens: 4000},
		config.Procurement.Qualification.SubjectFirst)

	for name, input := range map[string]string{
		"percent 100":      "procurement: {qualification: {subjectFirst: {percent: 100}}}",
		"percent over 100": "procurement: {qualification: {subjectFirst: {percent: 101}}}",
		"negative percent": "procurement: {qualification: {subjectFirst: {percent: -1}}}",
		"bad reasoning":    "procurement: {qualification: {subjectFirst: {reasoning: extreme}}}",
		"negative tokens":  "procurement: {qualification: {subjectFirst: {maxTokens: -5}}}",
	} {
		t.Run(name, func(t *testing.T) {
			_, decodeErr := decode(input)
			require.ErrorContains(t, decodeErr, "subjectFirst")
		})
	}
}

func TestSubjectFirstConfigPrices(t *testing.T) {
	var document yaml.Node
	require.NoError(t, yaml.Unmarshal([]byte(
		"procurement: {qualification: {subjectFirst: {percent: 5, priceInputPer1M: 0.1, priceOutputPer1M: 0.5}}}",
	), &document))
	config, err := DecodeConfigNode(document.Content[0])
	require.NoError(t, err)
	require.InDelta(t, 0.1, config.Procurement.Qualification.SubjectFirst.PriceInputPer1M, 1e-12)
	require.InDelta(t, 0.5, config.Procurement.Qualification.SubjectFirst.PriceOutputPer1M, 1e-12)

	require.NoError(t, yaml.Unmarshal([]byte(
		"procurement: {qualification: {subjectFirst: {priceOutputPer1M: -1}}}"), &document))
	_, err = DecodeConfigNode(document.Content[0])
	require.ErrorContains(t, err, "prices")
}

func TestSubjectSecondStageConfig(t *testing.T) {
	decode := func(input string) (*Config, error) {
		var document yaml.Node
		require.NoError(t, yaml.Unmarshal([]byte(input), &document))
		return DecodeConfigNode(document.Content[0])
	}
	// off by default: nothing is filled in
	config, err := decode("procurement: {qualification: {subjectFirst: {percent: 20}}}")
	require.NoError(t, err)
	require.Equal(t, SecondStageConfig{}, config.Procurement.Qualification.SubjectFirst.SecondStage)

	// enabled needs an explicit model: there is no default, the rest is filled in
	_, err = decode("procurement: {qualification: {subjectFirst: {percent: 20, secondStage: {enabled: true}}}}")
	require.ErrorContains(t, err, "secondStage.model is required")
	config, err = decode("procurement: {qualification: {subjectFirst: {percent: 20, " +
		"secondStage: {enabled: true, model: deepseek/deepseek-v4-flash}}}}")
	require.NoError(t, err)
	require.Equal(t, SecondStageConfig{
		Enabled: true, Model: "deepseek/deepseek-v4-flash", Reasoning: "low", MaxTokens: 2800,
	}, config.Procurement.Qualification.SubjectFirst.SecondStage)

	config, err = decode("procurement: {qualification: {subjectFirst: {percent: 5, secondStage: " +
		"{enabled: true, model: openai/gpt-oss-120b, reasoning: high, priceInputPer1M: 0.05}}}}")
	require.NoError(t, err)
	second := config.Procurement.Qualification.SubjectFirst.SecondStage
	require.Equal(t, "openai/gpt-oss-120b", second.Model)
	require.Equal(t, "high", second.Reasoning)
	require.EqualValues(t, 8192, second.MaxTokens)
	require.InDelta(t, 0.05, second.PriceInputPer1M, 1e-12)

	config, err = decode("procurement: {qualification: {subjectFirst: {percent: 5, secondStage: " +
		"{enabled: true, model: z-ai/glm-5.3-flash}}}}")
	require.NoError(t, err)
	require.Equal(t, "z-ai/glm-5.3-flash", config.Procurement.Qualification.SubjectFirst.SecondStage.Model)

	for name, input := range map[string]string{
		"needs percent":    "procurement: {qualification: {subjectFirst: {secondStage: {enabled: true}}}}",
		"closed model":     "procurement: {qualification: {subjectFirst: {percent: 5, secondStage: {enabled: true, model: anthropic/claude-sonnet-4.5}}}}",
		"glm not verified": "procurement: {qualification: {subjectFirst: {percent: 5, secondStage: {enabled: true, model: z-ai/glm-4-plus}}}}",
		"unknown model":    "procurement: {qualification: {subjectFirst: {percent: 5, secondStage: {enabled: true, model: openai/gpt-5}}}}",
		"bad reasoning":    "procurement: {qualification: {subjectFirst: {percent: 5, secondStage: {enabled: true, reasoning: extreme}}}}",
		"negative tokens":  "procurement: {qualification: {subjectFirst: {percent: 5, secondStage: {enabled: true, maxTokens: -1}}}}",
		"negative price":   "procurement: {qualification: {subjectFirst: {percent: 5, secondStage: {enabled: true, priceOutputPer1M: -1}}}}",
	} {
		t.Run(name, func(t *testing.T) {
			_, decodeErr := decode(input)
			require.ErrorContains(t, decodeErr, "secondStage")
		})
	}
	// a disabled second stage with junk settings (a closed model, no model) is not an error: it is not used
	_, err = decode(
		"procurement: {qualification: {subjectFirst: {percent: 5, secondStage: {model: anthropic/claude-opus}}}}")
	require.NoError(t, err)
}
