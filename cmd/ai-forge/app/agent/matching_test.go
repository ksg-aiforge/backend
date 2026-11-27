package agent

import (
	"github.com/stretchr/testify/require"
	"log/slog"
	"testing"
)

func TestDisabledMatchingHasNoDependencies(t *testing.T) {
	ss, close, err := matchingServices(&Config{}, slog.Default(), nil, nil)
	require.NoError(t, err)
	require.Empty(t, ss)
	require.Nil(t, close)
}
