package agent

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestDecodeConfigNodeProcurementDefaults(t *testing.T) {
	var document yaml.Node
	require.NoError(t, yaml.Unmarshal([]byte("procurement: {}"), &document))

	config, err := DecodeConfigNode(document.Content[0])
	require.NoError(t, err)
	require.Equal(t, 15*time.Minute, config.Procurement.DiscoveryInterval)
	require.Equal(t, time.Hour, config.Procurement.RefreshInterval)
	require.Equal(t, 24*time.Hour, config.Procurement.ReconcileInterval)
	require.Equal(t, time.Hour, config.Procurement.Overlap)
}

func TestConfigRejectsInvalidSource(t *testing.T) {
	for name, input := range map[string]string{
		"duplicate ID": "procurement: {sources: [{id: tektorg}, {id: tektorg}]}",
		"bad interval": "procurement: {sources: [{id: tektorg, discoveryInterval: -1s}]}",
	} {
		t.Run(name, func(t *testing.T) {
			var document yaml.Node
			require.NoError(t, yaml.Unmarshal([]byte(input), &document))

			_, err := DecodeConfigNode(document.Content[0])
			require.Error(t, err)
		})
	}
}
