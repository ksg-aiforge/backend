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
	subjectFirstDefaultReasoning = "low"
	subjectFirstDefaultMaxTokens = 2800
	subjectFirstHighMaxTokens    = 8192
	reasoningHigh                = "high"
	secondStagePath              = "procurement.qualification.subjectFirst.secondStage"
	subjectFirstPath             = "procurement.qualification.subjectFirst"
)

// SubjectFirstConfig configures the cascade that qualifies every procurement: a short first call decides
// the software_subject criterion from the lot text (the model comes from llmStages.procurementQualification),
// an optional second call checks the lots the first one accepted. It is on by default; Enabled false returns
// to the common path alone. Both choices are part of the pipeline version.
type SubjectFirstConfig struct {
	Enabled   *bool  `yaml:"enabled"`
	Reasoning string `yaml:"reasoning"`
	MaxTokens int32  `yaml:"maxTokens"`
	// Optional prices per 1M tokens for the cost estimate in the log ("estimate", not the bill).
	PriceInputPer1M  float64 `yaml:"priceInputPer1M"`
	PriceOutputPer1M float64 `yaml:"priceOutputPer1M"`

	SecondStage SecondStageConfig `yaml:"secondStage"`

	// Percent only catches the removed canary key: a config that still has it is refused, not ignored.
	Percent *int `yaml:"percent"`
}

// IsEnabled reports whether the cascade is on; the default is on.
func (c *SubjectFirstConfig) IsEnabled() bool { return c.Enabled == nil || *c.Enabled }

// SecondStageConfig is the second short call over lots the first stage accepted as software: it
// weeds out lots that are not software. Provider and key are those of llmStages.procurementQualification
// (openrouter); the model, reasoning and token limit are its own. The model has no default: it is
// required when enabled and must be one of the verified open-weight models.
// Off by default; works only with subjectFirst enabled.
type SecondStageConfig struct {
	Enabled   bool   `yaml:"enabled"`
	Model     string `yaml:"model"`
	Reasoning string `yaml:"reasoning"`
	MaxTokens int32  `yaml:"maxTokens"`
	// Optional prices per 1M tokens for the cost estimate in the log.
	PriceInputPer1M  float64 `yaml:"priceInputPer1M"`
	PriceOutputPer1M float64 `yaml:"priceOutputPer1M"`
}

func (c *SecondStageConfig) applyDefaults(firstStageEnabled bool) error {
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
	if !firstStageEnabled {
		return errors.New(secondStagePath + ".enabled requires " + subjectFirstPath + ".enabled")
	}
	c.Model = strings.TrimSpace(c.Model)
	if c.Model == "" {
		return errors.New(secondStagePath + ".model is required when the second stage is enabled")
	}
	if !qualification.OpenSubjectModel(c.Model) {
		return errors.New(secondStagePath + ".model must be a verified open-source model (" +
			strings.Join(qualification.OpenSubjectModels(), ", ") + ")")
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
	if c.Percent != nil {
		return errors.New(subjectFirstPath + ".percent removed in rules-v9; use subjectFirst.enabled")
	}
	if c.PriceInputPer1M < 0 || c.PriceOutputPer1M < 0 {
		return errors.New(subjectFirstPath + " prices cannot be negative")
	}
	if c.MaxTokens < 0 {
		return errors.New(subjectFirstPath + ".maxTokens cannot be negative")
	}
	if c.Reasoning == "" {
		c.Reasoning = subjectFirstDefaultReasoning
	}
	if !validReasoning(c.Reasoning) {
		return errors.New(subjectFirstPath + ".reasoning must be off, minimal, low, medium or high")
	}
	if c.MaxTokens == 0 {
		c.MaxTokens = subjectFirstDefaultMaxTokens
		if c.Reasoning == reasoningHigh {
			c.MaxTokens = subjectFirstHighMaxTokens
		}
	}
	enabled := c.IsEnabled()
	c.Enabled = &enabled
	return c.SecondStage.applyDefaults(enabled)
}

// cascadeSettings is the one place where the stages are described: the agent builds its models from
// it and every reader (and the agent itself) computes the version from it. The stage settings must
// already carry the defaults (SubjectFirstConfig.applyDefaults).
func cascadeSettings(
	stage LLMStageConfig, callTimeout time.Duration, subjectFirst SubjectFirstConfig,
) qualification.CascadeSettings {

	settings := qualification.CascadeSettings{Common: qualification.NeuralSettings{
		Provider: stage.Provider, Model: stage.Model, Reasoning: stage.Reasoning, MaxTokens: stage.MaxTokens,
		CallTimeout: callTimeout,
	}}
	if !subjectFirst.IsEnabled() {
		return settings
	}
	settings.Subject = &qualification.SubjectSettings{
		Provider: stage.Provider, Model: stage.Model, Reasoning: subjectFirst.Reasoning,
		MaxTokens: subjectFirst.MaxTokens, CallTimeout: callTimeout,
		PriceInputPer1M: subjectFirst.PriceInputPer1M, PriceOutputPer1M: subjectFirst.PriceOutputPer1M,
	}
	if sc := subjectFirst.SecondStage; sc.Enabled {
		settings.Second = &qualification.SubjectSettings{
			Provider: stage.Provider, Model: sc.Model, Reasoning: sc.Reasoning, MaxTokens: sc.MaxTokens,
			CallTimeout: callTimeout, PriceInputPer1M: sc.PriceInputPer1M, PriceOutputPer1M: sc.PriceOutputPer1M,
		}
	}
	return settings
}

// QualificationPipelineVersion is the version of qualification results for this config. The agent, the API,
// the matching, reconcile-tender-state and fixture export all call it, so one config gives one version.
// It applies the subjectFirst defaults itself: it does not depend on the converter, the keys, the
// worker count or on qualificationServices having run.
func QualificationPipelineVersion(config *Config) (string, error) {
	if config == nil {
		return "", errors.New("config is required")
	}
	var subjectFirst SubjectFirstConfig
	if config.Procurement.Qualification != nil {
		subjectFirst = config.Procurement.Qualification.SubjectFirst
	}
	if err := subjectFirst.applyDefaults(); err != nil {
		return "", err
	}
	return qualification.PipelineVersion(cascadeSettings(config.LLMStages[qualificationLLMStage], 0, subjectFirst))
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
	version, err := QualificationPipelineVersion(config)
	if err != nil {
		closeModel()
		return nil, nil, fmt.Errorf("computing qualification pipeline version: %w", err)
	}

	client := converterHTTPClient(75 * time.Second)
	var options []procurement.QualificationOption
	if subject != nil {
		options = append(options, procurement.WithSubjectFirst(subject),
			procurement.WithCommonCallTimeout(config.NeuralProxy.CallTimeout))
	}
	if second != nil {
		options = append(options, procurement.WithSubjectSecondStage(second))
	}
	handler := procurement.NewQualificationManager(
		db, qualification.NewConverter(client, converterURL, signer), model, version, log, options...,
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

// qualificationModel builds the qualification model and, when the cascade is on, the subject classifier
// (and the second stage when enabled) sharing its connection and key. The stages are nil when the
// cascade is off. subjectFirst must already carry its defaults.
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
	settings := cascadeSettings(stage, proxy.CallTimeout, subjectFirst)
	model, err := qualification.NewNeuralProxy(client, key, settings.Common)
	if err != nil {
		closeModel()
		return nil, nil, nil, nil, err
	}
	if settings.Subject == nil {
		return model, nil, nil, closeModel, nil
	}
	subject, err := qualification.NewSubjectClassifier(client, key, *settings.Subject)
	if err != nil {
		closeModel()
		return nil, nil, nil, nil, err
	}
	var second *qualification.SubjectVerifier
	if settings.Second != nil {
		second, err = qualification.NewSubjectVerifier(client, key, *settings.Second)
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
