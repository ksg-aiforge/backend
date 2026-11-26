package agent

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/manager/procurement"
	"git.limits.run/ksg/ai_forge/backend/pkg/runtime"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/qualification"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/worker"
	"git.limits.run/ksg/ai_forge/backend/storage"
)

const httpsScheme = "https"

type QualificationConfig struct {
	ConverterURL        string `yaml:"converterUrl"`
	DocumentOrigin      string `yaml:"documentOrigin"`
	OpenRouterTokenFile string `yaml:"openRouterTokenFile"`
	OpenRouterURL       string `yaml:"openRouterUrl"`
}

func qualificationServices(
	config ProcurementConfig, log *slog.Logger, db storage.ProcurementQualification,
) ([]runtime.Service, error) {

	if config.QualificationWorkers == 0 {
		return nil, nil
	}
	if config.QualificationWorkers < 0 {
		return nil, errors.New("qualification worker count cannot be negative")
	}
	if config.Qualification == nil {
		return nil, errors.New("procurement.qualification is required when qualification workers are enabled")
	}
	settings := config.Qualification
	converterURL, err := qualificationURL(settings.ConverterURL)
	if err != nil {
		return nil, fmt.Errorf("configuring qualification converter: %w", err)
	}
	originURL, err := qualificationURL(settings.DocumentOrigin)
	if err != nil || originURL.Scheme != httpsScheme {
		return nil, errors.New("qualification document origin must be an HTTPS URL")
	}
	routerURL := &url.URL{Scheme: httpsScheme, Host: "openrouter.ai", Path: "/api/v1"}
	if settings.OpenRouterURL != "" {
		routerURL, err = qualificationURL(settings.OpenRouterURL)
		if err != nil || routerURL.Scheme != httpsScheme {
			return nil, errors.New("qualification OpenRouter endpoint must be an HTTPS URL")
		}
	}
	key, err := os.ReadFile(filepath.Clean(settings.OpenRouterTokenFile))
	if err != nil || strings.TrimSpace(string(key)) == "" {
		return nil, errors.New("reading qualification OpenRouter token file")
	}

	client := &http.Client{
		Timeout: 75 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	version := qualification.PipelineVersion()
	handler := procurement.NewQualificationManager(
		db, qualification.NewConverter(client, converterURL, originURL),
		qualification.NewOpenRouter(client, routerURL, strings.TrimSpace(string(key)), version),
		version, log,
	)
	services := []runtime.Service{
		worker.NewScheduler(log, "scheduling qualification", handler.Schedule, 15*time.Second),
	}
	for range config.QualificationWorkers {
		services = append(services, worker.New(handler, log, entities.ProcurementStageQualification))
	}
	return services, nil
}

func qualificationURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != httpsScheme) ||
		u.User != nil || u.RawQuery != "" || u.Fragment != "" {

		return nil, errors.New("expected an HTTP endpoint without credentials, query or fragment")
	}
	return u, nil
}
