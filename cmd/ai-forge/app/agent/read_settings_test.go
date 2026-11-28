package agent

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"gopkg.in/yaml.v3"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/matching"
	"git.limits.run/ksg/ai_forge/backend/storage/meilisearch"
)

func TestTenderReadSettingsMatchAgentVersions(t *testing.T) {
	config := tenderVersionTestConfig()
	stages, err := matchingStageSettings(config, false)
	require.NoError(t, err)
	modelVersion, err := matching.PipelineVersion(stages)
	require.NoError(t, err)
	agentVersions, err := matchingVersions(config, modelVersion)
	require.NoError(t, err)

	readSettings, err := TenderReadSettings(config)
	require.NoError(t, err)
	require.Equal(t, entities.ProcurementFixtureSettings{
		QualificationVersion: agentVersions.Qualification,
		Index:                agentVersions.Index,
		MatchingPipeline:     agentVersions.Pipeline,
	}, readSettings)
}

func TestTenderReadSettingsRequireCompleteVersionInputsForReleaseAPI(t *testing.T) {
	_, err := TenderReadSettings(&Config{API: &APIConfig{RequireVersionSettings: true}})
	require.EqualError(t, err, "tender read version settings are required")
}

func TestRenderedAPIConfigPreservesVersionsWithoutAgentSecrets(t *testing.T) {
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("helm is required for the release config contract")
	}
	root, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	require.NoError(t, err)
	sourcePath := filepath.Join(root, "scripts", "deploy", "api-config", "testdata", "agent.yaml")
	outputPath := filepath.Join(t.TempDir(), "configmap.yaml")
	command := exec.CommandContext(
		t.Context(),
		"bash",
		filepath.Join(root, "scripts", "deploy", "api_config.sh"),
		"render",
		sourcePath,
		"0123456789abcdef0123456789abcdef01234567",
		outputPath,
	)
	require.NoError(t, command.Run())

	manifest, err := os.ReadFile(outputPath)
	require.NoError(t, err)
	var configMap struct {
		Data map[string]string `yaml:"data"`
	}
	require.NoError(t, yaml.NewDecoder(bytes.NewReader(manifest)).Decode(&configMap))
	projectedYAML := configMap.Data["api.yaml"]
	require.NotEmpty(t, projectedYAML)

	source, err := LoadConfig(sourcePath)
	require.NoError(t, err)
	var projectedDocument yaml.Node
	require.NoError(t, yaml.Unmarshal([]byte(projectedYAML), &projectedDocument))
	projected, err := DecodeConfigNode(projectedDocument.Content[0])
	require.NoError(t, err)
	sourceSettings, err := TenderReadSettings(source)
	require.NoError(t, err)
	projectedSettings, err := TenderReadSettings(projected)
	require.NoError(t, err)
	require.Equal(t, sourceSettings, projectedSettings)

	// the cascade of the source reaches the API: its version is the one of the agent, not the common path alone
	agentVersion, err := QualificationPipelineVersion(source)
	require.NoError(t, err)
	require.Equal(t, agentVersion, projectedSettings.QualificationVersion)
	require.True(t, projected.Procurement.Qualification.SubjectFirst.SecondStage.Enabled)
	commonOnly := *source
	commonOnly.Procurement = ProcurementConfig{}
	commonVersion, err := QualificationPipelineVersion(&commonOnly)
	require.NoError(t, err)
	require.NotEqual(t, commonVersion, projectedSettings.QualificationVersion)
	require.Zero(t, projected.Procurement.Qualification.SubjectFirst.PriceInputPer1M)

	require.True(t, projected.API.RequireVersionSettings)
	require.Empty(t, projected.Cockroach.User)
	require.Empty(t, projected.Cockroach.Password)
	require.Equal(t, "/var/run/ai-forge/cockroach/username", projected.Cockroach.UserFile)
	require.Equal(t, "/var/run/ai-forge/cockroach/password", projected.Cockroach.PasswordFile)
	require.Nil(t, projected.S3)
	require.Nil(t, projected.NeuralProxy)
	require.Empty(t, projected.Search.URL)
	require.Empty(t, projected.Search.SearchKeyFile)
	require.Empty(t, projected.Search.IndexKeyFile)
	require.Empty(t, projected.Search.EmbedderKey)
	for _, stage := range projected.LLMStages {
		require.Empty(t, stage.Key)
		require.Empty(t, stage.KeyFile)
	}
}

func tenderVersionTestConfig() *Config {
	stages := map[string]LLMStageConfig{
		qualificationLLMStage: {
			Provider: "openrouter", Model: "openai/gpt-oss-20b", Reasoning: "low", MaxTokens: 2800,
		},
		"procurementMatchExtract": {
			Provider: "openrouter", Model: "matching-model", Reasoning: "minimal", MaxTokens: 8192,
		},
		"procurementMatchQuery": {
			Provider: "openrouter", Model: "matching-model", Reasoning: "minimal", MaxTokens: 256,
		},
		"procurementMatchSelect": {
			Provider: "openrouter", Model: "matching-model", Reasoning: "minimal", MaxTokens: 8192,
		},
	}
	return &Config{
		API:       &APIConfig{RequireVersionSettings: true},
		LLMStages: stages,
		Search: &meilisearch.Config{
			Index: "products", Embedder: "catalog", TemplateBytes: 2048, Limit: 20, ExpandBelow: 5,
		},
	}
}
