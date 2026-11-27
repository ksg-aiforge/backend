package qualification

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"git.limits.run/ksg/ai_forge/backend/entities"
	proxyv1 "git.limits.run/ksg/ai_forge/backend/gen/proxy/v1"
)

const (
	subjectTextRunes     = 12000
	subjectTruncatedMark = "\n[…обрезано]"
	subjectSchemaName    = "software_subject"

	subjectLabelDescription = "описание"
	subjectLabelSubject     = "предмет закупки"
	subjectStageUnknown     = "unknown"
)

// subjectPrompt is replaceable: only this file changes when the prompt is revised.
//
//go:embed subject_first_prompt.txt
var subjectPrompt string

const subjectSchema = `{"type":"object","additionalProperties":false,` +
	`"required":["software_subject","mixed","reason","evidence"],"properties":{` +
	`"software_subject":{"type":"string","enum":["yes","no","unknown"]},` +
	`"mixed":{"type":"boolean"},"reason":{"type":"string"},"evidence":{"type":"string"}}}`

// SubjectSettings configures the subject-first classifier. The model must be the one
// configured for the qualification stage: NeuralProxy echoes it back and it is checked.
type SubjectSettings struct {
	Model       string
	Reasoning   string
	MaxTokens   int32
	CallTimeout time.Duration
}

// SubjectClassifier decides the software_subject criterion from the short text of a lot
// (title, positions, description) with its own prompt, without documents.
type SubjectClassifier struct {
	client      proxyv1.NeuralProxyAPIClient
	key         string
	model       string
	reasoning   proxyv1.ReasoningEffort
	maxTokens   int32
	callTimeout time.Duration
	session     string
	system      string
}

func NewSubjectClassifier(
	client proxyv1.NeuralProxyAPIClient, key string, settings SubjectSettings,
) (*SubjectClassifier, error) {

	model := strings.TrimSpace(settings.Model)
	if model == "" || settings.MaxTokens <= 0 {
		return nil, errors.New("subject classifier requires a model and a positive maxTokens")
	}
	if strings.TrimSpace(key) == "" {
		return nil, errors.New("subject classifier provider key is empty")
	}
	if settings.CallTimeout < 0 {
		return nil, errors.New("subject classifier call timeout cannot be negative")
	}
	timeout := settings.CallTimeout
	if timeout == 0 {
		timeout = neuralCallTimeout
	}
	effort, err := reasoningEffort(settings.Reasoning)
	if err != nil {
		return nil, err
	}
	system := strings.TrimSpace(subjectPrompt)
	if system == "" {
		return nil, errors.New("subject classifier prompt is empty")
	}
	identity := fmt.Sprintf("subject-first-v1\x00%s\x00%s\x00%q\x00%d\x00%s\x00%s",
		ProviderOpenRouter, model, effort, settings.MaxTokens, system, subjectSchema)
	return &SubjectClassifier{
		client: client, key: key, model: model, reasoning: effort, maxTokens: settings.MaxTokens,
		callTimeout: timeout, system: system,
		session: fingerprintNeuralSettings("ai-forge-procurement-subject\x00" + fingerprintNeuralSettings(identity)),
	}, nil
}

// InCanary reports whether a procurement belongs to the subject-first sample.
func InCanary(key entities.ProcurementKey, percent int) bool {
	if percent <= 0 {
		return false
	}
	if percent >= 100 {
		return true
	}
	hash := fnv.New32a()
	_, _ = hash.Write([]byte(key.Source + ":" + key.ExternalID))
	return int(hash.Sum32()%100) < percent
}

type subjectAnswer struct {
	SoftwareSubject string `json:"software_subject"`
	Mixed           bool   `json:"mixed"`
	Reason          string `json:"reason"`
	Evidence        string `json:"evidence"`
}

// Classify has the same contract as NeuralProxy.Assess for the software_subject criterion.
func (c *SubjectClassifier) Classify(
	ctx context.Context, input ModelRequest,
) ([]ModelFinding, ModelUsage, error) {

	usage := ModelUsage{Model: c.model}
	if len(input.Criteria) != 1 || input.Criteria[0] != entities.QualificationSoftware {
		return nil, usage, errors.New("subject classifier checks only software_subject")
	}
	text, fragments := subjectText(input.Evidence, input.LotID)
	if len(fragments) == 0 {
		return nil, usage, nil
	}
	user, err := subjectUserMessage(input.LotID, text)
	if err != nil {
		return nil, usage, err
	}
	request := &proxyv1.ChatRequest{
		Provider:        proxyv1.Provider_PROVIDER_OPENROUTER,
		Model:           c.model,
		SessionId:       proto.String(c.session),
		ReasoningEffort: c.reasoning,
		MaxTokens:       proto.Int32(c.maxTokens),
		Messages: []*proxyv1.Message{
			{Role: proxyv1.Role_ROLE_SYSTEM, Content: c.system},
			{Role: proxyv1.Role_ROLE_USER, Content: user},
		},
		ResponseFormat: &proxyv1.ResponseFormat{
			Kind: proxyv1.ResponseFormat_KIND_JSON_SCHEMA, Name: subjectSchemaName, Schema: subjectSchema,
		},
		Strictness: &proxyv1.Strictness{StructuredOutput: proxyv1.StrictnessLevel_STRICTNESS_LEVEL_REQUIRE},
	}
	ctx, cancel := context.WithTimeout(ctx, c.callTimeout)
	defer cancel()
	outgoing := metadata.AppendToOutgoingContext(ctx, "x-provider-key", c.key)
	response, err := c.client.Chat(outgoing, request)
	if err != nil {
		if ctx.Err() != nil {
			return nil, usage, ctx.Err()
		}
		code := status.Code(err)
		if code == codes.DeadlineExceeded {
			return nil, usage, context.DeadlineExceeded
		}
		return nil, usage, fmt.Errorf("calling subject chat through NeuralProxy: %s", code)
	}
	if response.GetModel() != c.model {
		return nil, usage, errors.New("NeuralProxy returned a different subject model")
	}
	usage = neuralUsage(response)
	if response.GetFinishReason() != proxyv1.FinishReason_FINISH_REASON_STOP ||
		!response.GetStructuredOutput().GetValid() {

		return nil, usage, errors.New("NeuralProxy did not complete a valid subject response")
	}
	finding, err := subjectFinding(response.GetContent(), input.LotID, fragments)
	if err != nil {
		return nil, usage, err
	}
	return []ModelFinding{finding}, usage, nil
}

// subjectFinding turns the model answer into a finding. Policy: yes/no keep their verdict
// and carry the quote as a citation; applyFinding then accepts them only when the quote is
// a verbatim substring of an applicable lot fragment. unknown and mixed stay unclear.
func subjectFinding(content, lotID string, fragments []EvidenceFragment) (ModelFinding, error) {
	var answer subjectAnswer
	decoder := json.NewDecoder(strings.NewReader(content))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&answer); err != nil {
		return ModelFinding{}, errors.New("invalid subject response")
	}
	reason := strings.TrimSpace(answer.Reason)
	if reason == "" {
		return ModelFinding{}, errors.New("subject response has no reason")
	}
	finding := ModelFinding{
		Code: entities.QualificationSoftware, LotID: lotID, Reason: reason, Stage: subjectStageUnknown,
		Evidence: []ModelCitation{}, subjectFirst: true,
	}
	switch answer.SoftwareSubject {
	case "yes", "no":
	case "unknown":
		finding.Verdict = entities.QualificationUnknown
		return finding, nil
	default:
		return ModelFinding{}, errors.New("invalid subject verdict")
	}
	if answer.Mixed {
		finding.Verdict = entities.QualificationUnknown
		return finding, nil
	}
	finding.Verdict = entities.QualificationVerdict(answer.SoftwareSubject)
	// With no matching fragment the citation has an empty ID, so verification fails
	// and the subject stays unknown with an unverified_finding reason.
	finding.Evidence = []ModelCitation{{ID: quoteFragmentID(answer.Evidence, fragments), Quote: answer.Evidence}}
	return finding, nil
}

// MarkSubjectFirst flags software_subject findings that came from the subject-first path so
// that their citation is checked as a verbatim substring of the lot text. The manager applies
// it to everything the subject classifier returns; other criteria are left untouched.
func MarkSubjectFirst(findings []ModelFinding) []ModelFinding {
	marked := make([]ModelFinding, len(findings))
	copy(marked, findings)
	for i := range marked {
		marked[i].subjectFirst = marked[i].Code == entities.QualificationSoftware
	}
	return marked
}

func quoteFragmentID(quote string, fragments []EvidenceFragment) string {
	quote = canonicalCitation(quote)
	if quote == "" {
		return ""
	}
	for _, fragment := range fragments {
		for _, line := range fragment.intactLines() {
			if strings.Contains(canonicalCitation(line), quote) {
				return fragment.ID
			}
		}
	}
	return ""
}

// subjectFragments selects the short subject text of a lot: title, procedure subject,
// positions and description. Documents are not used.
func subjectFragments(set EvidenceSet, lotID string) []EvidenceFragment {
	var result []EvidenceFragment
	for _, fragment := range set.Fragments {
		if fragment.document || !applicableFragment(fragment, lotID) || subjectSourceLabel(fragment.Source) == "" {
			continue
		}
		result = append(result, fragment)
	}
	return result
}

func subjectSourceLabel(source string) string {
	switch source {
	case cardTitleSource:
		return "название"
	case roseltorgProcedureSubjectSource:
		return "предмет процедуры"
	case "card.lots.items":
		return "позиция"
	}
	if name, ok := strings.CutPrefix(source, "card."); ok {
		switch normalized(name) {
		case "description", subjectLabelDescription:
			return subjectLabelDescription
		case subjectLabelSubject:
			return subjectLabelSubject
		}
	}
	return ""
}

// subjectText renders the fragments into the runner's text format and returns the fragments used.
func subjectText(set EvidenceSet, lotID string) (string, []EvidenceFragment) {
	fragments := subjectFragments(set, lotID)
	var out strings.Builder
	for _, fragment := range fragments {
		writeSubjectFragment(&out, fragment)
	}
	text := strings.TrimSpace(out.String())
	if runes := []rune(text); len(runes) > subjectTextRunes {
		text = string(runes[:subjectTextRunes]) + subjectTruncatedMark
	}
	return text, fragments
}

func writeSubjectFragment(out *strings.Builder, fragment EvidenceFragment) {
	label := subjectSourceLabel(fragment.Source)
	if fragment.Source == "card.lots.items" {
		head, rest, _ := strings.Cut(fragment.Text, "\n")
		if fragment.startsMidLine {
			head, rest = "", fragment.Text
		}
		writeSubjectLine(out, label, head)
		for _, line := range strings.Split(rest, "\n") {
			writeSubjectLine(out, subjectLabelDescription, line)
		}
		return
	}
	for _, line := range strings.Split(fragment.Text, "\n") {
		if label == subjectLabelDescription || label == subjectLabelSubject {
			// property fragments are rendered as "key: value"; drop the key
			if _, value, found := strings.Cut(line, ": "); found && !fragment.startsMidLine {
				line = value
			}
		}
		writeSubjectLine(out, label, line)
	}
}

func writeSubjectLine(out *strings.Builder, label, line string) {
	if line = strings.TrimSpace(line); line == "" {
		return
	}
	out.WriteString(label + ": " + line + "\n")
}

// subjectUserMessage is {"id":...,"text":...} without spaces and HTML escaping,
// byte-identical to the experiment runner with compact separators.
func subjectUserMessage(id, text string) (string, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(struct {
		ID   string `json:"id"`
		Text string `json:"text"`
	}{ID: id, Text: text}); err != nil {
		return "", fmt.Errorf("encoding subject input: %w", err)
	}
	return strings.TrimSuffix(buffer.String(), "\n"), nil
}
