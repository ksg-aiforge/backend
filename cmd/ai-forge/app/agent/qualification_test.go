package agent

import (
	"log/slog"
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
