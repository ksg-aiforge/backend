package qualification

import (
	"context"
	_ "embed"
	"strings"

	proxyv1 "git.limits.run/ksg/ai_forge/backend/gen/proxy/v1"
)

// subjectSecondPrompt is replaceable: only this file changes when the prompt is tuned
// for another model.
//
//go:embed subject_second_stage_prompt.txt
var subjectSecondPrompt string

// OpenSubjectModel reports whether the model belongs to the open-weight families the second stage
// may run on (openai/gpt-oss-*, z-ai/glm-*, deepseek/deepseek-*). Production never uses closed models.
func OpenSubjectModel(model string) bool {
	return strings.HasPrefix(model, subjectModelPrefix) || strings.HasPrefix(model, "z-ai/glm-") ||
		strings.HasPrefix(model, "deepseek/deepseek-")
}

// SubjectVerifier is the second, stricter pass over the same short lot text. It has its own
// model, reasoning, token limit and prompt, and the same answer schema and quote rules as
// the first stage (SubjectClassifier).
type SubjectVerifier struct{ inner *SubjectClassifier }

func NewSubjectVerifier(
	client proxyv1.NeuralProxyAPIClient, key string, settings SubjectSettings,
) (*SubjectVerifier, error) {

	inner, err := newSubjectClassifier(client, key, settings, subjectSecondPrompt, "subject-second-v1",
		"subject verifier needs an open-source model (openai/gpt-oss-*, z-ai/glm-*, "+
			"deepseek/deepseek-*) through openrouter", OpenSubjectModel)
	if err != nil {
		return nil, err
	}
	return &SubjectVerifier{inner: inner}, nil
}

// Verify has the contract of SubjectClassifier.Classify. The first-stage verdict is
// deliberately not part of the input.
func (v *SubjectVerifier) Verify(
	ctx context.Context, input ModelRequest,
) ([]ModelFinding, ModelUsage, error) {

	return v.inner.Classify(ctx, input)
}

// Info returns the settings and the version of the second stage for logs and the lease budget.
func (v *SubjectVerifier) Info() SubjectInfo { return v.inner.Info() }
