package agent

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"git.limits.run/ksg/ai_forge/backend/entities"
	proxyv1 "git.limits.run/ksg/ai_forge/backend/gen/proxy/v1"
	"git.limits.run/ksg/ai_forge/backend/manager/procurement"
	"git.limits.run/ksg/ai_forge/backend/pkg/runtime"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/qualification"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/worker"
	"git.limits.run/ksg/ai_forge/backend/storage"
)

const httpsScheme = "https"

type QualificationConfig struct {
	ConverterURL   string                  `yaml:"converterUrl"`
	DocumentOrigin string                  `yaml:"documentOrigin"`
	LLM            *QualificationLLMConfig `yaml:"llm"`
}

type QualificationLLMConfig struct {
	ProxyAddress    string `yaml:"proxyAddress"`
	Provider        string `yaml:"provider"`
	Model           string `yaml:"model"`
	Reasoning       string `yaml:"reasoning"`
	MaxTokens       int32  `yaml:"maxTokens"`
	ProviderKeyFile string `yaml:"providerKeyFile"`
}

func qualificationServices(
	config ProcurementConfig, log *slog.Logger, db storage.ProcurementQualification,
) ([]runtime.Service, func(), error) {

	if config.QualificationWorkers == 0 {
		return nil, nil, nil
	}
	if config.QualificationWorkers < 0 {
		return nil, nil, errors.New("qualification worker count cannot be negative")
	}
	if config.Qualification == nil {
		return nil, nil, errors.New("procurement.qualification is required when qualification workers are enabled")
	}
	settings := config.Qualification
	converterURL, err := qualificationURL(settings.ConverterURL)
	if err != nil {
		return nil, nil, fmt.Errorf("configuring qualification converter: %w", err)
	}
	originURL, err := qualificationURL(settings.DocumentOrigin)
	if err != nil || originURL.Scheme != httpsScheme {
		return nil, nil, errors.New("qualification document origin must be an HTTPS URL")
	}
	model, closeModel, err := qualificationModel(settings.LLM)
	if err != nil {
		return nil, nil, fmt.Errorf("configuring qualification model: %w", err)
	}

	client := &http.Client{
		Timeout: 75 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	handler := procurement.NewQualificationManager(
		db, qualification.NewConverter(client, converterURL, originURL), model, model.Version(), log,
	)
	services := []runtime.Service{
		worker.NewScheduler(log, "scheduling qualification", handler.Schedule, 15*time.Second),
	}
	for range config.QualificationWorkers {
		services = append(services, worker.New(handler, log, entities.ProcurementStageQualification))
	}
	return services, closeModel, nil
}

func qualificationModel(config *QualificationLLMConfig) (*qualification.NeuralProxy, func(), error) {
	if config == nil {
		return nil, nil, errors.New("procurement.qualification.llm is required when qualification workers are enabled")
	}

	address := strings.TrimSpace(config.ProxyAddress)
	host, port, err := net.SplitHostPort(address)
	portNumber, portErr := strconv.ParseUint(port, 10, 16)
	if err != nil || host == "" || strings.ContainsAny(host, "/ ?#@") || portErr != nil || portNumber == 0 {
		return nil, nil, errors.New("qualification llm.proxyAddress must be a host and port")
	}
	key, err := os.ReadFile(filepath.Clean(config.ProviderKeyFile))
	if err != nil {
		return nil, nil, errors.New("reading qualification llm.providerKeyFile")
	}

	// The proxy address is the deployment's trusted internal gRPC endpoint.
	connection, err := grpc.NewClient(address, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return nil, nil, fmt.Errorf("initializing NeuralProxy connection: %w", err)
	}
	closeModel := func() { _ = connection.Close() }
	model, err := qualification.NewNeuralProxy(
		proxyv1.NewNeuralProxyAPIClient(connection), strings.TrimSpace(string(key)), qualification.NeuralSettings{
			Provider:  config.Provider,
			Model:     config.Model,
			Reasoning: config.Reasoning,
			MaxTokens: config.MaxTokens,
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
