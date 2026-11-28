package agent

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"git.limits.run/ksg/ai_forge/backend/entities"
	proxyv1 "git.limits.run/ksg/ai_forge/backend/gen/proxy/v1"
	"git.limits.run/ksg/ai_forge/backend/manager/procurement"
	"git.limits.run/ksg/ai_forge/backend/pkg/runtime"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/qualification"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/worker"
	"git.limits.run/ksg/ai_forge/backend/storage"
)

const (
	httpsScheme           = "https"
	qualificationLLMStage = "procurementQualification"
)

type QualificationConfig struct {
	ConverterURL string             `yaml:"converterUrl"`
	SubjectFirst SubjectFirstConfig `yaml:"subjectFirst"`
}

const (
	subjectFirstMaxPercent       = 99
	subjectFirstDefaultReasoning = "low"
	subjectFirstDefaultMaxTokens = 2800
	subjectFirstHighMaxTokens    = 8192
	reasoningHigh                = "high"
	secondStagePath              = "procurement.qualification.subjectFirst.secondStage"
)

// SubjectFirstConfig enables the software-subject-first canary: Percent per cent of
// procurements (by hash of source and external id) get the subject criterion from a
// dedicated call on the short lot text. The model comes from llmStages.procurementQualification.
type SubjectFirstConfig struct {
	Percent   int    `yaml:"percent"`
	Reasoning string `yaml:"reasoning"`
	MaxTokens int32  `yaml:"maxTokens"`
	// Optional prices per 1M tokens for the cost estimate in the log ("estimate", not the bill).
	PriceInputPer1M  float64 `yaml:"priceInputPer1M"`
	PriceOutputPer1M float64 `yaml:"priceOutputPer1M"`

	SecondStage SecondStageConfig `yaml:"secondStage"`
}

// SecondStageConfig is the second short call over lots the first stage accepted as software: it
// weeds out lots that are not software. Provider and key are those of llmStages.procurementQualification
// (openrouter); the model, reasoning and token limit are its own. The model has no default: it is
// required when enabled and must be one of the verified open-weight models.
// Off by default; works only with subjectFirst.percent > 0.
type SecondStageConfig struct {
	Enabled   bool   `yaml:"enabled"`
	Model     string `yaml:"model"`
	Reasoning string `yaml:"reasoning"`
	MaxTokens int32  `yaml:"maxTokens"`
	// Optional prices per 1M tokens for the cost estimate in the log.
	PriceInputPer1M  float64 `yaml:"priceInputPer1M"`
	PriceOutputPer1M float64 `yaml:"priceOutputPer1M"`
}

func (c *SecondStageConfig) applyDefaults(percent int) error {
	if c.MaxTokens < 0 {
		return errors.New(secondStagePath + ".maxTokens cannot be negative")
	}
	if c.PriceInputPer1M < 0 || c.PriceOutputPer1M < 0 {
		return errors.New(secondStagePath + " prices cannot be negative")
	}
	if c.Reasoning != "" && !validReasoning(c.Reasoning) {
		return errors.New(secondStagePath + ".reasoning must be off, minimal, low, medium or high")
	}
	if !c.Enabled {
		return nil
	}
	if percent <= 0 {
		return errors.New(secondStagePath + ".enabled requires procurement.qualification.subjectFirst.percent > 0")
	}
	c.Model = strings.TrimSpace(c.Model)
	if c.Model == "" {
		return errors.New(secondStagePath + ".model is required when the second stage is enabled")
	}
	if !qualification.OpenSubjectModel(c.Model) {
		return errors.New(secondStagePath + ".model must be a verified open-source model (openai/gpt-oss-120b, " +
			"openai/gpt-oss-20b, deepseek/deepseek-v4-flash)")
	}
	if c.Reasoning == "" {
		c.Reasoning = subjectFirstDefaultReasoning
	}
	if c.MaxTokens == 0 {
		c.MaxTokens = subjectFirstDefaultMaxTokens
		if c.Reasoning == reasoningHigh {
			c.MaxTokens = subjectFirstHighMaxTokens
		}
	}
	return nil
}

func validReasoning(value string) bool {
	switch value {
	case "off", "minimal", "low", "medium", reasoningHigh:
		return true
	default:
		return false
	}
}

func (c *SubjectFirstConfig) applyDefaults() error {
	// 100 per cent is not a canary but a change of the pipeline: it needs its own MR with a new rules
	// version that includes the subject prompt, shared by the API and matching readers.
	if c.Percent < 0 || c.Percent > subjectFirstMaxPercent {
		return errors.New("procurement.qualification.subjectFirst.percent must be between 0 and 99")
	}
	if c.PriceInputPer1M < 0 || c.PriceOutputPer1M < 0 {
		return errors.New("procurement.qualification.subjectFirst prices cannot be negative")
	}
	if c.MaxTokens < 0 {
		return errors.New("procurement.qualification.subjectFirst.maxTokens cannot be negative")
	}
	if c.Reasoning == "" {
		c.Reasoning = subjectFirstDefaultReasoning
	}
	if !validReasoning(c.Reasoning) {
		return errors.New("procurement.qualification.subjectFirst.reasoning must be off, minimal, low, medium or high")
	}
	if c.MaxTokens == 0 {
		c.MaxTokens = subjectFirstDefaultMaxTokens
		if c.Reasoning == reasoningHigh {
			c.MaxTokens = subjectFirstHighMaxTokens
		}
	}
	return c.SecondStage.applyDefaults(c.Percent)
}

func qualificationServices(
	config *Config, log *slog.Logger, db storage.ProcurementQualification,
	signer qualification.AttachmentURLSigner,
) ([]runtime.Service, func(), error) {

	if config.Procurement.QualificationWorkers == 0 {
		return nil, nil, nil
	}
	if config.Procurement.QualificationWorkers < 0 {
		return nil, nil, errors.New("qualification worker count cannot be negative")
	}
	if config.Procurement.Qualification == nil {
		return nil, nil, errors.New("procurement.qualification is required when qualification workers are enabled")
	}
	settings := config.Procurement.Qualification
	converterURL, err := qualificationURL(settings.ConverterURL)
	if err != nil {
		return nil, nil, fmt.Errorf("configuring qualification converter: %w", err)
	}
	subjectSettings := settings.SubjectFirst
	if err = subjectSettings.applyDefaults(); err != nil {
		return nil, nil, err
	}
	model, subject, second, closeModel, err := qualificationModel(config.NeuralProxy, config.LLMStages, subjectSettings)
	if err != nil {
		return nil, nil, fmt.Errorf("configuring qualification model: %w", err)
	}

	client := converterHTTPClient(75 * time.Second)
	var options []procurement.QualificationOption
	if subject != nil {
		options = append(options, procurement.WithSubjectFirst(subject, subjectSettings.Percent),
			procurement.WithCommonCallTimeout(config.NeuralProxy.CallTimeout))
	}
	if second != nil {
		options = append(options, procurement.WithSubjectSecondStage(second))
	}
	handler := procurement.NewQualificationManager(
		db, qualification.NewConverter(client, converterURL, signer), model, model.Version(), log, options...,
	)
	services := []runtime.Service{
		worker.NewScheduler(log, "scheduling qualification", handler.Schedule, 15*time.Second),
	}
	for range config.Procurement.QualificationWorkers {
		services = append(services, worker.New(handler, log, entities.ProcurementStageQualification))
	}
	return services, closeModel, nil
}

func converterHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// qualificationModel builds the qualification model and, when the subject-first canary is on,
// the subject classifier sharing its connection and key. The classifier is nil at percent 0.
func qualificationModel(
	proxy *NeuralProxyConfig, stages map[string]LLMStageConfig, subjectFirst SubjectFirstConfig,
) (*qualification.NeuralProxy, *qualification.SubjectClassifier, *qualification.SubjectVerifier, func(), error) {

	stage, ok := stages[qualificationLLMStage]
	if !ok {
		return nil, nil, nil, nil, errors.New("llmStages.procurementQualification is required")
	}
	key, err := stageKey(stage)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	if key == "" {
		return nil, nil, nil, nil, errors.New("llmStages.procurementQualification.key is required")
	}
	connection, err := openNeuralProxyConnection(proxy)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	closeModel := func() { _ = connection.Close() }
	client := proxyv1.NewNeuralProxyAPIClient(connection)
	model, err := qualification.NewNeuralProxy(
		client, key, qualification.NeuralSettings{
			Provider:    stage.Provider,
			Model:       stage.Model,
			Reasoning:   stage.Reasoning,
			MaxTokens:   stage.MaxTokens,
			CallTimeout: proxy.CallTimeout,
		},
	)
	if err != nil {
		closeModel()
		return nil, nil, nil, nil, err
	}
	if subjectFirst.Percent == 0 {
		return model, nil, nil, closeModel, nil
	}
	subject, err := qualification.NewSubjectClassifier(client, key, qualification.SubjectSettings{
		Provider:    stage.Provider,
		Model:       stage.Model,
		Reasoning:   subjectFirst.Reasoning,
		MaxTokens:   subjectFirst.MaxTokens,
		CallTimeout: proxy.CallTimeout, PriceInputPer1M: subjectFirst.PriceInputPer1M,
		PriceOutputPer1M: subjectFirst.PriceOutputPer1M,
	})
	if err != nil {
		closeModel()
		return nil, nil, nil, nil, err
	}

	var second *qualification.SubjectVerifier
	if sc := subjectFirst.SecondStage; sc.Enabled {
		second, err = qualification.NewSubjectVerifier(client, key, qualification.SubjectSettings{
			Provider: stage.Provider, Model: sc.Model, Reasoning: sc.Reasoning, MaxTokens: sc.MaxTokens,
			CallTimeout: proxy.CallTimeout, PriceInputPer1M: sc.PriceInputPer1M, PriceOutputPer1M: sc.PriceOutputPer1M,
		})
		if err != nil {
			closeModel()
			return nil, nil, nil, nil, err
		}
	}
	return model, subject, second, closeModel, nil
}

func qualificationURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != httpsScheme) ||
		u.User != nil || u.RawQuery != "" || u.Fragment != "" {

		return nil, errors.New("expected an HTTP endpoint without credentials, query or fragment")
	}
	return u, nil
}
