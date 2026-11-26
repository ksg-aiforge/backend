package agent

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAllSourcesRegistered(t *testing.T) {
	ids := []string{"tektorg", "mosreg", "clickmarket", "sberb2b", "bidzaar", "roseltorg", "fabrikant", "rts"}
	for _, id := range ids {
		t.Run(id, func(t *testing.T) {
			result, err := newSource(SourceConfig{ID: id})
			require.NoError(t, err)
			require.NotNil(t, result)
		})
	}
}
