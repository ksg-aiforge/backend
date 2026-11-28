package qualification

import (
	"context"
	_ "embed"
	"slices"
	"strings"

	proxyv1 "git.limits.run/ksg/ai_forge/backend/gen/proxy/v1"
)

// subjectSecondAddendum is appended to the first-stage prompt (subjectPrompt + "\n\n" + addendum):
// it carries only the extra boundaries of the second stage and never the answer format, so the
// first prompt stays the single source of the format and the quote rules.
//
//go:embed subject_second_stage_prompt.txt
var subjectSecondAddendum string

const (
	gptOSS120BModel          = "openai/gpt-oss-120b"
	secondStageDeepSeekModel = "deepseek/deepseek-v4-flash"
)

// openSubjectModels is the explicit list of verified open-weight models the second stage may run on.
// Add a model only after its licence has been checked.
// glm-5.3-flash: open weights, MIT licence (checked against the Hugging Face card on 28.11;
// read the LICENSE file before enabling it).
func openSubjectModels() []string {
	return []string{gptOSS120BModel, "openai/gpt-oss-20b", secondStageDeepSeekModel, "z-ai/glm-5.3-flash"}
}

// OpenSubjectModels returns the names of the verified open-weight models, for configuration errors.
func OpenSubjectModels() []string { return openSubjectModels() }

// OpenSubjectModel reports whether the model is in the list of verified open-weight models. The
// second stage runs only on them: any model outside the list, closed or unverified, is refused.
func OpenSubjectModel(model string) bool {
	return slices.Contains(openSubjectModels(), model)
}

// SubjectVerifier is the second, stricter pass over the same short lot text. It has its own
// model, reasoning, token limit and prompt, and the same answer schema and quote rules as
// the first stage (SubjectClassifier).
type SubjectVerifier struct{ inner *SubjectClassifier }

func NewSubjectVerifier(
	client proxyv1.NeuralProxyAPIClient, key string, settings SubjectSettings,
) (*SubjectVerifier, error) {

	inner, err := newSubjectClassifier(client, key, settings, secondStageSpec())
	if err != nil {
		return nil, err
	}
	return &SubjectVerifier{inner: inner}, nil
}

func secondStageSpec() subjectSpec {
	return subjectSpec{
		prompt: subjectPrompt + "\n\n" + subjectSecondAddendum, tag: "subject-second-v1",
		modelError: "subject verifier needs a verified open-source model (" + strings.Join(openSubjectModels(), ", ") +
			") through openrouter",
		allowed: OpenSubjectModel,
	}
}

// SecondStageVersion is the version of the second stage for a reader: no key, no connection, the same
// value as SubjectVerifier.Info().Version for the same settings.
func SecondStageVersion(settings SubjectSettings) (string, error) {
	checked, err := checkSubjectSettings(settings, secondStageSpec())
	return checked.version, err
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
