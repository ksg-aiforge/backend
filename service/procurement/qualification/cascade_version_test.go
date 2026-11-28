package qualification

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	proxyv1 "git.limits.run/ksg/ai_forge/backend/gen/proxy/v1"
)

func testCascadeSettings() CascadeSettings {
	subject := SubjectSettings{Provider: ProviderOpenRouter, Model: testModel, Reasoning: "low", MaxTokens: 2800}
	second := SubjectSettings{
		Provider: ProviderOpenRouter, Model: "openai/gpt-oss-120b", Reasoning: "low", MaxTokens: 2800,
	}
	return CascadeSettings{Common: testNeuralSettings(), Subject: &subject, Second: &second}
}

func cascadeVersion(t *testing.T, settings CascadeSettings) string {
	t.Helper()
	version, err := PipelineVersion(settings)
	require.NoError(t, err)
	return version
}

func TestPipelineVersionChangesWithEveryIdentityField(t *testing.T) {
	base := cascadeVersion(t, testCascadeSettings())
	require.Equal(t, base, cascadeVersion(t, testCascadeSettings()), "the version is deterministic")

	mutations := map[string]func(*CascadeSettings){
		"common model":      func(s *CascadeSettings) { s.Common.Model = "openai/gpt-oss-120b" },
		"common reasoning":  func(s *CascadeSettings) { s.Common.Reasoning = "high" },
		"common max tokens": func(s *CascadeSettings) { s.Common.MaxTokens = 4000 },
		"common provider":   func(s *CascadeSettings) { s.Common.Provider = "anthropic" },
		"first stage off":   func(s *CascadeSettings) { s.Subject, s.Second = nil, nil },
		"first model":       func(s *CascadeSettings) { s.Subject.Model = "openai/gpt-oss-120b" },
		"first reasoning":   func(s *CascadeSettings) { s.Subject.Reasoning = "high" },
		"first max tokens":  func(s *CascadeSettings) { s.Subject.MaxTokens = 8192 },
		"second stage off":  func(s *CascadeSettings) { s.Second = nil },
		"second model":      func(s *CascadeSettings) { s.Second.Model = "deepseek/deepseek-v4-flash" },
		"second reasoning":  func(s *CascadeSettings) { s.Second.Reasoning = "high" },
		"second max tokens": func(s *CascadeSettings) { s.Second.MaxTokens = 8192 },
	}
	seen := map[string]string{base: "base"}
	for name, mutate := range mutations {
		settings := testCascadeSettings()
		mutate(&settings)
		version := cascadeVersion(t, settings)
		require.NotEqual(t, base, version, name)
		if other, dup := seen[version]; dup {
			require.Failf(t, "versions of different pipelines coincide", "%s and %s", name, other)
		}
		seen[version] = name
	}
}

func TestPipelineVersionIgnoresPricesAndTimeouts(t *testing.T) {
	base := cascadeVersion(t, testCascadeSettings())
	settings := testCascadeSettings()
	settings.Common.CallTimeout = 5 * time.Second
	settings.Subject.CallTimeout = 7 * time.Second
	settings.Subject.PriceInputPer1M, settings.Subject.PriceOutputPer1M = 0.1, 0.5
	settings.Second.CallTimeout = 9 * time.Second
	settings.Second.PriceInputPer1M, settings.Second.PriceOutputPer1M = 0.2, 0.7
	require.Equal(t, base, cascadeVersion(t, settings))
}

func TestPipelineVersionIsNotTheOldRulesVersion(t *testing.T) {
	settings := testCascadeSettings()
	old := commonVersion(settings.Common, testModel, mustEffort(t, settings.Common.Reasoning))
	require.NotEqual(t, old, cascadeVersion(t, settings))
	settings.Subject, settings.Second = nil, nil
	require.NotEqual(t, old, cascadeVersion(t, settings), "even with the cascade off the tag is rules-v9")
}

func TestPipelineVersionSecondStageNeedsTheFirst(t *testing.T) {
	settings := testCascadeSettings()
	settings.Subject = nil
	_, err := PipelineVersion(settings)
	require.Error(t, err)
}

func TestPipelineVersionValidatesStages(t *testing.T) {
	settings := testCascadeSettings()
	settings.Subject.Model = "anthropic/claude-opus"
	_, err := PipelineVersion(settings)
	require.ErrorContains(t, err, "gpt-oss")

	settings = testCascadeSettings()
	settings.Second.Model = "anthropic/claude-opus"
	_, err = PipelineVersion(settings)
	require.Error(t, err)

	settings = testCascadeSettings()
	settings.Common.Reasoning = "extreme"
	_, err = PipelineVersion(settings)
	require.Error(t, err)
}

func TestStageVersionsMatchTheConstructors(t *testing.T) {
	settings := testCascadeSettings()
	classifier, err := NewSubjectClassifier(testChatClient(t, subjectReply("")), testKey, *settings.Subject)
	require.NoError(t, err)
	want, err := SubjectVersion(*settings.Subject)
	require.NoError(t, err)
	require.Equal(t, want, classifier.Info().Version, "the reader needs no key to get the version")

	verifier, err := NewSubjectVerifier(testChatClient(t, subjectReply("")), testKey, *settings.Second)
	require.NoError(t, err)
	want, err = SecondStageVersion(*settings.Second)
	require.NoError(t, err)
	require.Equal(t, want, verifier.Info().Version)

	first, err := SubjectVersion(*settings.Second)
	require.NoError(t, err)
	require.NotEqual(t, want, first, "the stages never share a version")
}

func TestCommonSessionDoesNotDependOnTheCascade(t *testing.T) {
	// the prompt cache of the common path must survive the move to rules-v9
	proxy, err := NewNeuralProxy(testChatClient(t, subjectReply("")), testKey, testNeuralSettings())
	require.NoError(t, err)
	require.Equal(t, fingerprintNeuralSettings("ai-forge-procurement-qualification\x00"+proxy.Version()), proxy.session)
	require.Equal(t, commonVersion(testNeuralSettings(), testModel, mustEffort(t, reasoningLow)), proxy.Version())
}

func mustEffort(t *testing.T, value string) proxyv1.ReasoningEffort {
	t.Helper()
	effort, err := reasoningEffort(value)
	require.NoError(t, err)
	return effort
}
