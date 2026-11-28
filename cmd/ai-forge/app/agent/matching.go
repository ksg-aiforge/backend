package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"git.limits.run/ksg/ai_forge/backend/entities"
	proxy "git.limits.run/ksg/ai_forge/backend/gen/proxy/v1"
	"git.limits.run/ksg/ai_forge/backend/manager/procurement"
	"git.limits.run/ksg/ai_forge/backend/pkg/cockroach"
	"git.limits.run/ksg/ai_forge/backend/pkg/runtime"
	"git.limits.run/ksg/ai_forge/backend/service/catalog"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/matching"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/qualification"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/worker"
	crdb "git.limits.run/ksg/ai_forge/backend/storage/cockroach"
	"git.limits.run/ksg/ai_forge/backend/storage/meilisearch"
)

func stageKey(c LLMStageConfig) (string, error) {
	if c.KeyFile != "" {
		return meilisearch.ReadKey(c.KeyFile)
	}
	return strings.TrimSpace(c.Key), nil
}

func matchingServices(
	c *Config,
	log *slog.Logger,
	db *crdb.Storage,
	signer qualification.AttachmentURLSigner,
) ([]runtime.Service, func(), error) {

	if c.Procurement.MatchingWorkers == 0 {
		return nil, nil, nil
	}
	m, closeMatching, err := newMatchingManager(c, log, db, signer)
	if err != nil {
		return nil, nil, err
	}
	services := []runtime.Service{worker.NewScheduler(log, "scheduling catalog matching", m.Schedule, 15*time.Second)}
	for range c.Procurement.MatchingWorkers {
		services = append(services, worker.New(m, log, "matching"))
	}
	return services, closeMatching, nil
}

func newMatchingManager(
	c *Config,
	log *slog.Logger,
	db *crdb.Storage,
	signer qualification.AttachmentURLSigner,
) (*procurement.MatchingManager, func(), error) {

	if c.Search == nil || c.Procurement.Qualification == nil {
		return nil, nil, errors.New("matching requires meilisearch and qualification converter settings")
	}
	endpoint, err := qualificationURL(c.Procurement.Qualification.ConverterURL)
	if err != nil {
		return nil, nil, err
	}
	key, err := meilisearch.ReadKey(c.Search.SearchKeyFile)
	if err != nil {
		return nil, nil, err
	}
	index, err := meilisearch.New(*c.Search, key)
	if err != nil {
		return nil, nil, err
	}
	stages, err := matchingStageSettings(c, true)
	if err != nil {
		return nil, nil, err
	}
	conn, err := openNeuralProxyConnection(c.NeuralProxy)
	if err != nil {
		return nil, nil, err
	}
	closeConn := func() { _ = conn.Close() }
	client := proxy.NewNeuralProxyAPIClient(conn)
	models, err := matching.NewNeural(client, db, stages, c.NeuralProxy.CallTimeout, log)
	if err != nil {
		closeConn()
		return nil, nil, err
	}
	v, err := matchingVersions(c, models.Version)
	if err != nil {
		closeConn()
		return nil, nil, err
	}
	httpClient := &http.Client{
		Timeout:       75 * time.Second,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse },
	}
	docs := qualification.NewConverter(httpClient, endpoint, signer)
	pages := catalog.NewFetcher(
		source.NewPublicClientWithConns(30*time.Second, 250*time.Millisecond, max(c.Procurement.MatchingWorkers, 1)),
		"AI-Forge/1.0",
	)
	selector := matching.Selector{Model: models, Index: index, Catalog: db, Pages: pages}
	return procurement.NewMatchingManager(db, docs, models, selector, v), closeConn, nil
}
func matchingStageSettings(c *Config, withKeys bool) (map[string]matching.StageConfig, error) {
	stages := map[string]matching.StageConfig{}
	for id, name := range map[string]string{matching.ExtractStage: "procurementMatchExtract", matching.QueryStage: "procurementMatchQuery", matching.SelectStage: "procurementMatchSelect"} {
		cfg := c.LLMStages[name]
		k := ""
		var e error
		if withKeys {
			k, e = stageKey(cfg)
		}
		if e != nil {
			return nil, e
		}
		if cfg.Provider != qualification.ProviderOpenRouter {
			return nil, fmt.Errorf("invalid %s provider", name)
		}
		stages[id] = matching.StageConfig{Model: cfg.Model, Reasoning: cfg.Reasoning, MaxTokens: cfg.MaxTokens, Key: k}
	}
	return stages, nil
}
func matchingVersions(c *Config, modelsVersion string) (procurement.MatchingVersions, error) {
	if c.Search == nil {
		return procurement.MatchingVersions{}, errors.New("missing meilisearch settings")
	}
	cfg := c.LLMStages[qualificationLLMStage]
	v, err := qualification.PipelineVersion(
		qualification.NeuralSettings{
			Provider:  cfg.Provider,
			Model:     cfg.Model,
			Reasoning: cfg.Reasoning,
			MaxTokens: cfg.MaxTokens,
		},
	)
	return procurement.MatchingVersions{
		Index:         c.Search.Index,
		Qualification: v,
		Pipeline:      matching.Digest(modelsVersion, c.Search.SearchVersion(), "pricing-and-eligibility-v5"),
	}, err
}
func matchingReader(c *Config, db *crdb.Storage) (*procurement.MatchingManager, error) {
	stages, err := matchingStageSettings(c, false)
	if err != nil {
		return nil, err
	}
	modelsVersion, err := matching.PipelineVersion(stages)
	if err != nil {
		return nil, err
	}
	v, err := matchingVersions(c, modelsVersion)
	if err != nil {
		return nil, err
	}
	return procurement.NewMatchingManager(db, nil, nil, matching.Selector{}, v), nil
}
func matchingResultCommand(flags *Flags) *cobra.Command {
	var name, id, lot string
	cmd := &cobra.Command{
		Use:   "matching-result",
		Short: "Read the current matching result for a procurement or lot",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if name == "" || id == "" {
				return errors.New("source and external-id are required")
			}
			cfg, err := LoadConfig(flags.Config)
			if err != nil {
				return err
			}
			db, err := cockroach.New(cmd.Context(), cfg.Cockroach, flags.Logger())
			if err != nil {
				return err
			}
			defer db.Close()
			mgr, err := matchingReader(cfg, crdb.New(flags.Logger(), db))
			if err != nil {
				return err
			}
			res, err := mgr.GetMatching(cmd.Context(), entities.ProcurementKey{Source: name, ExternalID: id}, lot)
			if err != nil {
				return err
			}
			return json.NewEncoder(cmd.OutOrStdout()).Encode(res)
		},
	}
	cmd.Flags().StringVar(&name, "source", "", "Procurement source")
	cmd.Flags().StringVar(&id, "external-id", "", "Source procurement identifier")
	cmd.Flags().StringVar(&lot, "lot", "", "Admission lot identifier")
	return cmd
}
