package agent

import (
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestQualificationServicesDisabled(t *testing.T) {
	services, err := qualificationServices(ProcurementConfig{}, slog.Default(), nil)
	require.NoError(t, err)
	require.Empty(t, services)
}

func TestQualificationRequiresConfiguredDocumentRoute(t *testing.T) {
	_, err := qualificationServices(ProcurementConfig{QualificationWorkers: 2}, slog.Default(), nil)
	require.Error(t, err)
}

func TestQualificationRegistersIndependentWorkers(t *testing.T) {
	keyFile := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(keyFile, []byte("test-only"), 0600))
	cfg := ProcurementConfig{
		QualificationWorkers: 2,
		Qualification: &QualificationConfig{
			ConverterURL:        "http://converter.example.invalid",
			DocumentOrigin:      "https://files.example.invalid",
			OpenRouterTokenFile: keyFile,
		},
	}
	services, err := qualificationServices(cfg, slog.Default(), nil)
	require.NoError(t, err)
	require.Len(t, services, 3)
	require.NotSame(t, services[1], services[2])
}
