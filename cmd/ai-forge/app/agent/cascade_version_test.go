package agent

import (
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"git.limits.run/ksg/ai_forge/backend/service/procurement/matching"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/qualification"
)

func decodeCascadeConfig(t *testing.T, input string) (*Config, error) {
	t.Helper()
	var document yaml.Node
	require.NoError(t, yaml.Unmarshal([]byte(input), &document))
	return DecodeConfigNode(document.Content[0])
}

func TestSubjectFirstIsOnByDefaultAndPercentIsRefused(t *testing.T) {
	config, err := decodeCascadeConfig(t, "procurement: {qualification: {converterUrl: 'http://c.invalid'}}")
	require.NoError(t, err)
	first := config.Procurement.Qualification.SubjectFirst
	require.True(t, first.IsEnabled())
	require.Equal(t, "low", first.Reasoning)

	config, err = decodeCascadeConfig(t, "procurement: {qualification: {subjectFirst: {enabled: false}}}")
	require.NoError(t, err)
	require.False(t, config.Procurement.Qualification.SubjectFirst.IsEnabled())

	for _, value := range []string{"0", "20", "99", "100"} {
		_, err = decodeCascadeConfig(t, "procurement: {qualification: {subjectFirst: {percent: "+value+"}}}")
		require.ErrorContains(t, err, "percent removed in rules-v9; use subjectFirst.enabled", value)
	}
	_, err = decodeCascadeConfig(t, "procurement: {qualification: {subjectFirst: {percent: null}}}")
	require.NoError(t, err, "an explicit null is the same as no key")
}

func TestSecondStageNeedsTheFirst(t *testing.T) {
	_, err := decodeCascadeConfig(t, "procurement: {qualification: {subjectFirst: {enabled: false, "+
		"secondStage: {enabled: true, model: openai/gpt-oss-120b}}}}")
	require.ErrorContains(t, err, "secondStage.enabled requires")
}

func cascadeTestConfig(t *testing.T, subjectFirst string) *Config {
	t.Helper()
	config := tenderVersionTestConfig()
	parsed, err := decodeCascadeConfig(t, "procurement: {qualification: {converterUrl: 'http://c.invalid', "+
		"subjectFirst: "+subjectFirst+"}}")
	require.NoError(t, err)
	config.Procurement = parsed.Procurement
	return config
}

func versionOf(t *testing.T, config *Config) string {
	t.Helper()
	version, err := QualificationPipelineVersion(config)
	require.NoError(t, err)
	return version
}

func TestQualificationPipelineVersionFollowsTheCascade(t *testing.T) {
	second := "{enabled: true, model: openai/gpt-oss-120b}"
	base := versionOf(t, cascadeTestConfig(t, "{secondStage: "+second+"}"))
	require.Equal(t, base, versionOf(t, cascadeTestConfig(t, "{enabled: true, secondStage: "+second+"}")),
		"enabled defaults to true")
	require.Equal(t, base, versionOf(t, cascadeTestConfig(t,
		"{reasoning: low, maxTokens: 2800, priceInputPer1M: 0.1, secondStage: "+second+"}")),
		"explicit defaults and prices do not change the version")

	for name, subjectFirst := range map[string]string{
		"off":               "{enabled: false}",
		"first stage only":  "{}",
		"first reasoning":   "{reasoning: high, secondStage: " + second + "}",
		"first max tokens":  "{maxTokens: 4000, secondStage: " + second + "}",
		"second model":      "{secondStage: {enabled: true, model: openai/gpt-oss-20b}}",
		"second reasoning":  "{secondStage: {enabled: true, model: openai/gpt-oss-120b, reasoning: high}}",
		"second max tokens": "{secondStage: {enabled: true, model: openai/gpt-oss-120b, maxTokens: 4000}}",
	} {
		require.NotEqual(t, base, versionOf(t, cascadeTestConfig(t, subjectFirst)), name)
	}

	other := cascadeTestConfig(t, "{secondStage: "+second+"}")
	stage := other.LLMStages[qualificationLLMStage]
	stage.Model = "openai/gpt-oss-120b"
	other.LLMStages[qualificationLLMStage] = stage
	require.NotEqual(t, base, versionOf(t, other), "the model of the common path is part of the version")
}

func TestQualificationPipelineVersionIsTheSameForAgentAndReaders(t *testing.T) {
	for name, subjectFirst := range map[string]string{
		"cascade":    "{secondStage: {enabled: true, model: openai/gpt-oss-120b}}",
		"first only": "{}",
		"off":        "{enabled: false}",
	} {
		t.Run(name, func(t *testing.T) {
			config := cascadeTestConfig(t, subjectFirst)
			want := versionOf(t, config)

			stages, err := matchingStageSettings(config, false)
			require.NoError(t, err)
			modelVersion, err := matching.PipelineVersion(stages)
			require.NoError(t, err)
			versions, err := matchingVersions(config, modelVersion)
			require.NoError(t, err)
			require.Equal(t, want, versions.Qualification)

			read, err := TenderReadSettings(config)
			require.NoError(t, err)
			require.Equal(t, want, read.QualificationVersion)

			// The agent builds its stages from the same settings the version is made of.
			config.NeuralProxy = &NeuralProxyConfig{Endpoint: "neural-proxy.example.invalid:9090"}
			config.LLMStages[qualificationLLMStage] = withKey(config.LLMStages[qualificationLLMStage])
			model, first, second, closeModel, err := qualificationModel(
				config.NeuralProxy, config.LLMStages, config.Procurement.Qualification.SubjectFirst)
			require.NoError(t, err)
			t.Cleanup(closeModel)
			settings := cascadeSettings(config.LLMStages[qualificationLLMStage], 0,
				config.Procurement.Qualification.SubjectFirst)
			got, err := qualification.PipelineVersion(settings)
			require.NoError(t, err)
			require.Equal(t, want, got)
			require.NotNil(t, model)
			require.Equal(t, settings.Subject != nil, first != nil)
			require.Equal(t, settings.Second != nil, second != nil)
			if first != nil {
				stageVersion, versionErr := qualification.SubjectVersion(*settings.Subject)
				require.NoError(t, versionErr)
				require.Equal(t, stageVersion, first.Info().Version)
			}
			if second != nil {
				stageVersion, versionErr := qualification.SecondStageVersion(*settings.Second)
				require.NoError(t, versionErr)
				require.Equal(t, stageVersion, second.Info().Version)
			}
		})
	}
}

func withKey(stage LLMStageConfig) LLMStageConfig {
	stage.Key = "test-qualification-key"
	return stage
}

func TestQualificationPipelineVersionWithoutQualificationBlockMatchesTheDefaultAgent(t *testing.T) {
	// A reader config (the API) may carry no procurement block at all: it must read as the defaults.
	without := tenderVersionTestConfig()
	with := cascadeTestConfig(t, "{}")
	require.Equal(t, versionOf(t, without), versionOf(t, with))
}

func TestQualificationPipelineVersionIgnoresWorkersConverterAndKeys(t *testing.T) {
	// qualificationWorkers: 0 leaves qualificationServices before any default is applied: the version of
	// such an agent (reconcile, export) must still be the one of the agent that works.
	working := cascadeTestConfig(t, "{secondStage: {enabled: true, model: openai/gpt-oss-120b}}")
	working.Procurement.QualificationWorkers = 20
	working.LLMStages[qualificationLLMStage] = withKey(working.LLMStages[qualificationLLMStage])
	idle := cascadeTestConfig(t, "{secondStage: {enabled: true, model: openai/gpt-oss-120b}}")
	idle.Procurement.QualificationWorkers = 0
	idle.Procurement.Qualification.ConverterURL = ""
	require.Equal(t, versionOf(t, working), versionOf(t, idle))

	// a config that never went through DecodeConfigNode (no defaults applied) gives the same version
	raw := tenderVersionTestConfig()
	raw.Procurement.Qualification = &QualificationConfig{SubjectFirst: SubjectFirstConfig{
		SecondStage: SecondStageConfig{Enabled: true, Model: "openai/gpt-oss-120b"},
	}}
	require.Equal(t, versionOf(t, working), versionOf(t, raw))
}

func TestQualificationPipelineVersionGolden(t *testing.T) {
	// Pins rules-v9 for the shared test agent config; update it only with a deliberate change of the pipeline.
	// (Changed by the merge of main: the first stage is subject-first-v4 (v3 was byte-identical to the canary on main).)
	config, err := LoadConfig("../../../../scripts/deploy/api-config/testdata/agent.yaml")
	require.NoError(t, err)
	require.Equal(t, "1d2b51db71ee6e22948be3830a8bc122c9bb1a852044d898990407c9f63f92b9", versionOf(t, config))
}
