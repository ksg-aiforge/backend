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

const secondTestModel = "z-ai/glm-5.3-flash"

func TestSubjectVerifierUsesOwnPromptSettingsAndSession(t *testing.T) {
	var got *proxyv1.ChatRequest
	handler := func(_ context.Context, r *proxyv1.ChatRequest) (*proxyv1.ChatResponse, error) {
		got = r
		response, err := subjectReply(
			`{"software_subject":"yes","mixed":false,"reason":"лицензии","evidence":"Лицензия Альфа-Учёт"}`,
		)(nil, r)
		response.Model = secondTestModel
		return response, err
	}
	settings := SubjectSettings{
		Provider: ProviderOpenRouter, Model: secondTestModel, Reasoning: "low", MaxTokens: 2800,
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
	require.Equal(t, secondTestModel, got.GetModel())
	require.Equal(t, strings.TrimSpace(subjectSecondPrompt), got.GetMessages()[0].GetContent())
	require.NotEqual(t, strings.TrimSpace(subjectPrompt), got.GetMessages()[0].GetContent())
	require.Equal(t, proxyv1.ReasoningEffort_REASONING_EFFORT_LOW, got.GetReasoningEffort())
	require.EqualValues(t, 2800, got.GetMaxTokens())
	require.Equal(t, subjectSchema, got.GetResponseFormat().GetSchema()) //nolint:testifylint // byte equality

	info := verifier.Info()
	require.Equal(t, secondTestModel, info.Model)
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
	for _, model := range []string{"z-ai/glm-5.3-flash", "openai/gpt-oss-120b", "openai/gpt-oss-20b"} {
		require.NoError(t, build(ProviderOpenRouter, model), model)
	}
	for _, model := range []string{
		"anthropic/claude-sonnet-4.5", "anthropic/claude-haiku-4.5", "openai/gpt-5", "google/gemini-2.5-pro", "",
	} {
		require.Error(t, build(ProviderOpenRouter, model), model)
	}
	require.ErrorContains(t, build("anthropic", "z-ai/glm-5.3-flash"), "openrouter")
	require.ErrorContains(t, build("", "z-ai/glm-5.3-flash"), "openrouter")

	_, err := NewSubjectVerifier(testChatClient(t, subjectReply("")), "", SubjectSettings{
		Provider: ProviderOpenRouter, Model: secondTestModel, Reasoning: "low", MaxTokens: 2800,
	})
	require.Error(t, err)

	// the first stage keeps its narrower rule
	_, err = NewSubjectClassifier(testChatClient(t, subjectReply("")), testKey, SubjectSettings{
		Provider: ProviderOpenRouter, Model: secondTestModel, Reasoning: "low", MaxTokens: 2800,
	})
	require.ErrorContains(t, err, "gpt-oss")
}

func TestSubjectSecondPromptCoversBoundaries(t *testing.T) {
	for _, want := range []string{"1С:ERP", "виртуальная АТС", "предустановленной ОС", "Размытые названия", "дословно"} {
		require.Contains(t, strings.ToLower(subjectSecondPrompt), strings.ToLower(want))
	}
	require.True(t, strings.HasPrefix(subjectSecondPrompt, strings.TrimSpace(subjectPrompt)))
}
