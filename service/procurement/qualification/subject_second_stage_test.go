package qualification

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
	proxyv1 "git.limits.run/ksg/ai_forge/backend/gen/proxy/v1"
)

func TestSubjectVerifierUsesOwnPromptSettingsAndSession(t *testing.T) {
	var got *proxyv1.ChatRequest
	handler := func(_ context.Context, r *proxyv1.ChatRequest) (*proxyv1.ChatResponse, error) {
		got = r
		response, err := subjectReply(
			`{"software_subject":"yes","mixed":false,"reason":"лицензии","evidence":"Лицензия Альфа-Учёт"}`,
		)(nil, r)
		response.Model = secondStageDeepSeekModel
		return response, err
	}
	settings := SubjectSettings{
		Provider: ProviderOpenRouter, Model: secondStageDeepSeekModel, Reasoning: "low", MaxTokens: 2800,
		CallTimeout: 40 * time.Second,
	}
	verifier, err := NewSubjectVerifier(testChatClient(t, handler), testKey, settings)
	require.NoError(t, err)
	findings, _, err := verifier.Verify(t.Context(), ModelRequest{
		Evidence: subjectEvidence(), Criteria: []string{entities.QualificationSoftware}, LotID: "1",
	})
	require.NoError(t, err)
	require.Len(t, findings, 1)
	require.Equal(t, OriginSubjectFirst, findings[0].Origin, "same quote rules as the first stage")
	require.Equal(t, secondStageDeepSeekModel, got.GetModel())
	require.Equal(t, strings.TrimSpace(subjectPrompt+"\n\n"+subjectSecondAddendum), got.GetMessages()[0].GetContent())
	require.NotEqual(t, strings.TrimSpace(subjectPrompt), got.GetMessages()[0].GetContent())
	require.Equal(t, proxyv1.ReasoningEffort_REASONING_EFFORT_LOW, got.GetReasoningEffort())
	require.EqualValues(t, 2800, got.GetMaxTokens())
	require.Equal(t, subjectSchema, got.GetResponseFormat().GetSchema()) //nolint:testifylint // byte equality

	info := verifier.Info()
	require.Equal(t, secondStageDeepSeekModel, info.Model)
	require.Equal(t, "low", info.Reasoning)
	require.EqualValues(t, 2800, info.MaxTokens)
	require.Equal(t, 40*time.Second, info.CallTimeout)
	require.NotEmpty(t, info.Version)

	// the same settings on the first stage never share a session or a version with the second
	same := settings
	same.Model = testModel
	first, err := NewSubjectClassifier(testChatClient(t, subjectReply("")), testKey, same)
	require.NoError(t, err)
	other, err := NewSubjectVerifier(testChatClient(t, subjectReply("")), testKey, same)
	require.NoError(t, err)
	require.NotEqual(t, first.session, other.inner.session)
	require.NotEqual(t, first.Info().Version, other.Info().Version)
}

func TestSubjectVerifierAllowsOnlyOpenModelsThroughOpenRouter(t *testing.T) {
	build := func(provider, model string) error {
		_, err := NewSubjectVerifier(testChatClient(t, subjectReply("")), testKey, SubjectSettings{
			Provider: provider, Model: model, Reasoning: "low", MaxTokens: 2800,
		})
		return err
	}
	for _, model := range []string{"openai/gpt-oss-120b", "openai/gpt-oss-20b", "deepseek/deepseek-v4-flash", "z-ai/glm-5.3-flash"} {
		require.NoError(t, build(ProviderOpenRouter, model), model)
	}
	for _, model := range []string{
		"z-ai/glm-4-plus", "z-ai/glm-4.6", "deepseek/deepseek-chat", "anthropic/claude-sonnet-4.5",
		"anthropic/claude-haiku-4.5", "openai/gpt-4o", "openai/gpt-5", "google/gemini-2.5-pro", "",
	} {
		require.Error(t, build(ProviderOpenRouter, model), model)
	}
	require.ErrorContains(t, build("anthropic", secondStageDeepSeekModel), "openrouter")
	require.ErrorContains(t, build("", secondStageDeepSeekModel), "openrouter")

	_, err := NewSubjectVerifier(testChatClient(t, subjectReply("")), "", SubjectSettings{
		Provider: ProviderOpenRouter, Model: secondStageDeepSeekModel, Reasoning: "low", MaxTokens: 2800,
	})
	require.Error(t, err)

	// the first stage keeps its narrower rule
	_, err = NewSubjectClassifier(testChatClient(t, subjectReply("")), testKey, SubjectSettings{
		Provider: ProviderOpenRouter, Model: secondStageDeepSeekModel, Reasoning: "low", MaxTokens: 2800,
	})
	require.ErrorContains(t, err, "gpt-oss")
}

func TestSubjectSecondPromptIsAnAddendumToTheFirst(t *testing.T) {
	addendum := strings.ToLower(subjectSecondAddendum)
	for _, want := range []string{"предустановленной ос", "дословно"} {
		require.Contains(t, addendum, want)
	}
	// every boundary of the addendum moves the answer to yes or no: unknown is the first prompt's default
	for _, useless := range []string{"1с:erp", "виртуальная атс", "размытые названия"} {
		require.NotContains(t, addendum, useless)
	}
	// the addendum never redefines the answer format or the quote rules of the first prompt
	for _, format := range []string{"software_subject", "json", "yes/no/unknown", "evidence", "reason", "mixed"} {
		require.NotContains(t, addendum, format)
	}
	require.Less(t, len(subjectSecondAddendum), len(subjectPrompt)/2, "an addendum, not a copy")
	require.NotContains(t, subjectSecondAddendum, strings.TrimSpace(subjectPrompt)[:200])
}
