package agent

import (
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestQualificationServicesDisabled(t *testing.T) {
	services, closeModel, err := qualificationServices(ProcurementConfig{}, slog.Default(), nil)
	require.NoError(t, err)
	require.Empty(t, services)
	require.Nil(t, closeModel)
}

func TestQualificationRequiresConfiguredDocumentRoute(t *testing.T) {
	_, _, err := qualificationServices(ProcurementConfig{QualificationWorkers: 2}, slog.Default(), nil)
	require.Error(t, err)
}

func TestQualificationRegistersIndependentWorkers(t *testing.T) {
	keyFile := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(keyFile, []byte("test-only"), 0600))
	cfg := ProcurementConfig{
		QualificationWorkers: 2,
		Qualification: &QualificationConfig{
			ConverterURL:   "http://converter.example.invalid",
			DocumentOrigin: "https://files.example.invalid",
			LLM: &QualificationLLMConfig{
				ProxyAddress: "neural-proxy.example.invalid:9090", Provider: "openrouter",
				Model: "openai/gpt-oss-20b", Reasoning: "low", MaxTokens: 2800, ProviderKeyFile: keyFile,
			},
		},
	}
	services, closeModel, err := qualificationServices(cfg, slog.Default(), nil)
	require.NoError(t, err)
	t.Cleanup(closeModel)
	require.Len(t, services, 3)
	require.NotSame(t, services[1], services[2])
}

func TestQualificationRequiresProxyAddress(t *testing.T) {
	cfg := ProcurementConfig{
		QualificationWorkers: 1,
		Qualification: &QualificationConfig{
			ConverterURL: "http://converter.example.invalid", DocumentOrigin: "https://files.example.invalid",
			LLM: &QualificationLLMConfig{ProxyAddress: "https://neural-proxy.example.invalid"},
		},
	}
	_, closeModel, err := qualificationServices(cfg, slog.Default(), nil)
	require.ErrorContains(t, err, "proxyAddress")
	require.Nil(t, closeModel)
}
