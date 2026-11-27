package agent

import (
	"log/slog"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDisabledMatchingHasNoDependencies(t *testing.T) {
	ss, closeMatching, err := matchingServices(&Config{}, slog.Default(), nil, nil)
	require.NoError(t, err)
	require.Empty(t, ss)
	require.Nil(t, closeMatching)
}
