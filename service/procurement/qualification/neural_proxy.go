package qualification

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"git.limits.run/ksg/ai_forge/backend/entities"
	proxyv1 "git.limits.run/ksg/ai_forge/backend/gen/proxy/v1"
)

const (
	ProviderOpenRouter = "openrouter"
	reasoningLow       = "low"
	reasoningMedium    = "medium"
	ReasoningHigh      = "high"
	neuralCallTimeout  = 75 * time.Second
	firstCallWaitLimit = 30 * time.Second
	cacheUsageField    = "openrouter.prompt_tokens_details.cached_tokens"

	// DefaultAssessmentBudget bounds a common assessment with default settings.
	DefaultAssessmentBudget = neuralCallTimeout + firstCallWaitLimit
)

//go:embed prompt.txt
var prompt string

const findingsSchema = `{
  "type":"object","additionalProperties":false,"required":["findings"],
  "properties":{"findings":{"type":"array","minItems":1,"maxItems":1,"items":{
    "type":"object","additionalProperties":false,
    "required":["code","verdict","lot_id","reason","stage","value","currency","evidence"],
    "properties":{
      "code":{"type":"string","enum":["software_subject","nmc_limit","simplified_submission","smb_open"]},
      "verdict":{"type":"string","enum":["yes","no","unclear"]},
      "lot_id":{"type":"string"},
      "reason":{"type":"string"},
      "stage":{"type":"string","enum":["submission","performance","unknown"]},
      "value":{"type":"string"},
      "currency":{"type":"string"},
      "evidence":{"type":"array","maxItems":2,"items":{"type":"object","additionalProperties":false,
        "required":["id","quote"],"properties":{"id":{"type":"string"},"quote":{"type":"string"}}}}
    }
  }}}
}`

type NeuralSettings struct {
	Provider    string
	Model       string
	Reasoning   string
	MaxTokens   int32
	CallTimeout time.Duration
}

type NeuralProxy struct {
	client      proxyv1.NeuralProxyAPIClient
	key         string
	model       string
	reasoning   proxyv1.ReasoningEffort
	maxTokens   int32
	callTimeout time.Duration
	version     string
	session     string

	mu    sync.Mutex
	first chan struct{}
	warm  bool
}

func NewNeuralProxy(client proxyv1.NeuralProxyAPIClient, key string, settings NeuralSettings) (*NeuralProxy, error) {
	if settings.Provider != ProviderOpenRouter {
		return nil, errors.New("qualification llm.provider must be openrouter")
	}
	model := strings.TrimSpace(settings.Model)
	if model == "" || settings.MaxTokens <= 0 {
		return nil, errors.New("qualification llm requires a model and a positive maxTokens")
	}
	if strings.TrimSpace(key) == "" {
		return nil, errors.New("qualification provider key is empty")
	}

	timeout := settings.CallTimeout
	if timeout < 0 {
		return nil, errors.New("qualification neural proxy call timeout cannot be negative")
	}
	if timeout == 0 {
		timeout = neuralCallTimeout
	}

	effort, err := reasoningEffort(settings.Reasoning)
	if err != nil {
		return nil, err
	}
	version := commonVersion(settings, model, effort)

	return &NeuralProxy{
		client:      client,
		key:         key,
		model:       model,
		reasoning:   effort,
		maxTokens:   settings.MaxTokens,
		callTimeout: timeout,
		version:     version,
		session:     fingerprintNeuralSettings("ai-forge-procurement-qualification\x00" + version),
	}, nil
}

// CascadeSettings is everything that decides what a stored qualification result means: the common
// path and the two short subject stages. Subject nil means the cascade is off; Second without Subject
// is refused. Prices and call timeouts are not part of the version.
type CascadeSettings struct {
	Common  NeuralSettings
	Subject *SubjectSettings
	Second  *SubjectSettings
}

const (
	// pipelineTag changes with the rules of the whole pipeline; rules-v8 was the common path alone.
	pipelineTag = "rules-v9"
	// cascadeLogic marks the logic that joins the stages (how a verdict of a stage is used, the
	// lot limit); change it when that logic changes and stored results must be recomputed.
	cascadeLogic = "cascade-v1"
	// CascadeMaxLots is the largest number of lots a procurement may have to go through the short
	// stages: a bigger one keeps the common path for the lease budget.
	CascadeMaxLots = 4

	stageOff = "off"
	// commonIdentityTag is the legacy tag of the common path identity. It keeps the NeuralProxy
	// session, and so its prompt cache, unchanged: the common path itself did not change in rules-v9.
	commonIdentityTag = "rules-v8"
)

// PipelineVersion lets the agent and every result reader agree on the version of a stored result
// without opening a model connection: the common path, the first and the second stage.
func PipelineVersion(s CascadeSettings) (string, error) {
	effort, err := reasoningEffort(s.Common.Reasoning)
	if err != nil {
		return "", err
	}
	first, second := stageOff, stageOff
	if s.Second != nil && s.Subject == nil {
		return "", errors.New("the second subject stage needs the first one")
	}
	if s.Subject != nil {
		if first, err = SubjectVersion(*s.Subject); err != nil {
			return "", err
		}
	}
	if s.Second != nil {
		if second, err = SecondStageVersion(*s.Second); err != nil {
			return "", err
		}
	}
	common := commonVersion(s.Common, strings.TrimSpace(s.Common.Model), effort)
	return fingerprintNeuralSettings(fmt.Sprintf("%s\x00%s\x00%d\x00common=%s\x00first=%s\x00second=%s",
		pipelineTag, cascadeLogic, CascadeMaxLots, common, first, second)), nil
}

func commonVersion(settings NeuralSettings, model string, effort proxyv1.ReasoningEffort) string {
	identity := fmt.Sprintf("%s\x00neural-proxy-v1\x00%s\x00%s\x00%q\x00%d\x00%d\x00%s\x00%s",
		commonIdentityTag, documentSourceVersion, settings.Provider, model, effort,
		settings.MaxTokens, prompt, findingsSchema)
	return fingerprintNeuralSettings(identity)
}

func fingerprintNeuralSettings(identity string) string {
	digest := sha256.Sum256([]byte(identity))
	return hex.EncodeToString(digest[:])
}

// ValidateReasoning checks a configured qualification reasoning level.
func ValidateReasoning(value string) error {
	_, err := reasoningEffort(value)
	return err
}

func reasoningEffort(value string) (proxyv1.ReasoningEffort, error) {
	switch value {
	case "off":
		return proxyv1.ReasoningEffort_REASONING_EFFORT_UNSPECIFIED, nil
	case "minimal":
		return proxyv1.ReasoningEffort_REASONING_EFFORT_MINIMAL, nil
	case reasoningLow:
		return proxyv1.ReasoningEffort_REASONING_EFFORT_LOW, nil
	case reasoningMedium:
		return proxyv1.ReasoningEffort_REASONING_EFFORT_MEDIUM, nil
	case ReasoningHigh:
		return proxyv1.ReasoningEffort_REASONING_EFFORT_HIGH, nil
	default:
		return 0, errors.New("qualification llm.reasoning must be off, minimal, low, medium or high")
	}
}

func (c *NeuralProxy) Version() string {
	return c.version
}

// AssessmentBudget includes waiting for the first request to warm the common model.
func (c *NeuralProxy) AssessmentBudget() time.Duration {
	const maxDuration = time.Duration(1<<63 - 1)
	return min(c.callTimeout, maxDuration-firstCallWaitLimit) + firstCallWaitLimit
}

func (c *NeuralProxy) Assess(ctx context.Context, input ModelRequest) ([]ModelFinding, ModelUsage, error) {
	if len(input.Criteria) != 1 {
		return nil, ModelUsage{}, errors.New("qualification requires exactly one criterion")
	}
	first, err := c.acquire(ctx, firstCallWaitLimit)
	if err != nil {
		return nil, ModelUsage{}, err
	}
	result, usage, err := c.assess(ctx, input)
	if first {
		c.mu.Lock()
		c.warm = err == nil
		close(c.first)
		c.first = nil
		c.mu.Unlock()
	}
	return result, usage, err
}

func (c *NeuralProxy) acquire(ctx context.Context, wait time.Duration) (bool, error) {
	waitCtx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	for {
		if err := waitCtx.Err(); err != nil {
			return false, err
		}
		c.mu.Lock()
		first := c.first
		switch {
		case c.warm:
			c.mu.Unlock()
			return false, nil
		case first == nil:
			c.first = make(chan struct{})
			c.mu.Unlock()
			return true, nil
		default:
			c.mu.Unlock()
		}
		select {
		case <-waitCtx.Done():
			return false, waitCtx.Err()
		case <-first:
		}
	}
}

func (c *NeuralProxy) assess(ctx context.Context, input ModelRequest) ([]ModelFinding, ModelUsage, error) {
	usage := ModelUsage{Model: c.model}
	suffix, err := json.Marshal(input)
	if err != nil {
		return nil, usage, fmt.Errorf("encoding qualification input: %w", err)
	}

	request := &proxyv1.ChatRequest{
		Provider:        proxyv1.Provider_PROVIDER_OPENROUTER,
		Model:           c.model,
		SessionId:       proto.String(c.session),
		ReasoningEffort: c.reasoning,
		MaxTokens:       proto.Int32(c.maxTokens),
		Messages: []*proxyv1.Message{
			{Role: proxyv1.Role_ROLE_SYSTEM, Content: prompt},
			{Role: proxyv1.Role_ROLE_USER, Content: string(suffix)},
		},
		ResponseFormat: &proxyv1.ResponseFormat{
			Kind:   proxyv1.ResponseFormat_KIND_JSON_SCHEMA,
			Name:   "procurement_findings",
			Schema: findingsSchema,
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
		return nil, usage, fmt.Errorf("calling qualification chat through NeuralProxy: %s", code)
	}
	if response.GetModel() != c.model {
		return nil, usage, errors.New("NeuralProxy returned a different qualification model")
	}
	usage = neuralUsage(response)
	if response.GetFinishReason() != proxyv1.FinishReason_FINISH_REASON_STOP ||
		!response.GetStructuredOutput().GetValid() {

		return nil, usage, errors.New("NeuralProxy did not complete a valid qualification response")
	}

	findings, err := decodeFindings(response.GetContent(), input.Criteria[0], input.LotID)
	return findings, usage, err
}

func neuralUsage(response *proxyv1.ChatResponse) ModelUsage {
	result := ModelUsage{Model: response.GetModel()}
	if usage := response.GetUsage(); usage != nil {
		result.PromptTokens = proto.Int64(usage.GetPromptTokens())
		result.CompletionTokens = proto.Int64(usage.GetCompletionTokens())
		_, reported := usage.GetProviderRaw()[cacheUsageField]
		if reported || usage.GetCachedTokens() > 0 {
			result.CachedTokens = proto.Int64(usage.GetCachedTokens())
		}
	}
	return result
}

func decodeFindings(content, criterion, lotID string) ([]ModelFinding, error) {
	var answer struct {
		Findings []ModelFinding `json:"findings"`
	}
	decoder := json.NewDecoder(strings.NewReader(content))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&answer); err != nil || len(answer.Findings) != 1 {
		return nil, errors.New("invalid qualification response")
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return nil, errors.New("unexpected data after qualification findings")
	}
	finding := &answer.Findings[0]
	if finding.Code != criterion || finding.LotID != lotID || strings.TrimSpace(finding.Reason) == "" ||
		len(finding.Evidence) > 2 || finding.Evidence == nil {

		return nil, errors.New("qualification finding does not match requested criterion or lot")
	}
	switch string(finding.Verdict) {
	case string(entities.QualificationYes), string(entities.QualificationNo):
		if len(finding.Evidence) == 0 {
			return nil, errors.New("qualification finding is missing its citation")
		}
	case "unclear":
		finding.Verdict = entities.QualificationUnknown
	default:
		return nil, errors.New("invalid qualification verdict")
	}
	return answer.Findings, nil
}
