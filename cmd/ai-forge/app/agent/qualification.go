package agent

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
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
	ConverterURL string `yaml:"converterUrl"`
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
	model, closeModel, err := qualificationModel(config.NeuralProxy, config.LLMStages)
	if err != nil {
		return nil, nil, fmt.Errorf("configuring qualification model: %w", err)
	}

	client := converterHTTPClient(75 * time.Second)
	handler := procurement.NewQualificationManager(
		db, qualification.NewConverter(client, converterURL, signer), model, model.Version(), log,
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

func qualificationModel(
	proxy *NeuralProxyConfig, stages map[string]LLMStageConfig,
) (*qualification.NeuralProxy, func(), error) {

	stage, ok := stages[qualificationLLMStage]
	if !ok {
		return nil, nil, errors.New("llmStages.procurementQualification is required")
	}
	key, err := stageKey(stage)
	if err != nil {
		return nil, nil, err
	}
	if key == "" {
		return nil, nil, errors.New("llmStages.procurementQualification.key is required")
	}
	connection, err := openNeuralProxyConnection(proxy)
	if err != nil {
		return nil, nil, err
	}
	closeModel := func() { _ = connection.Close() }
	model, err := qualification.NewNeuralProxy(
		proxyv1.NewNeuralProxyAPIClient(connection), key, qualification.NeuralSettings{
			Provider:    stage.Provider,
			Model:       stage.Model,
			Reasoning:   stage.Reasoning,
			MaxTokens:   stage.MaxTokens,
			CallTimeout: proxy.CallTimeout,
		},
	)
	if err != nil {
		closeModel()
		return nil, nil, err
	}

	return model, closeModel, nil
}

func qualificationURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != httpsScheme) ||
		u.User != nil || u.RawQuery != "" || u.Fragment != "" {

		return nil, errors.New("expected an HTTP endpoint without credentials, query or fragment")
	}
	return u, nil
}
