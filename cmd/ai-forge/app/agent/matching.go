package agent

import (
	"encoding/json"
	"errors"
	"fmt"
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
	"github.com/spf13/cobra"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

func stageKey(c LLMStageConfig) (string, error) {
	if c.KeyFile != "" {
		return meilisearch.ReadKey(c.KeyFile)
	}
	return strings.TrimSpace(c.Key), nil
}
func matchingServices(c *Config, log *slog.Logger, db *crdb.Storage, signer qualification.AttachmentURLSigner) ([]runtime.Service, func(), error) {
	if c.Procurement.MatchingWorkers == 0 {
		return nil, nil, nil
	}
	m, close, err := newMatchingManager(c, log, db, signer)
	if err != nil {
		return nil, nil, err
	}
	services := []runtime.Service{worker.NewScheduler(log, "scheduling catalog matching", m.Schedule, 15*time.Second)}
	for range c.Procurement.MatchingWorkers {
		services = append(services, worker.New(m, log, "matching"))
	}
	return services, close, nil
}
func newMatchingManager(c *Config, log *slog.Logger, db *crdb.Storage, signer qualification.AttachmentURLSigner) (*procurement.MatchingManager, func(), error) {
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
	stages := map[string]matching.StageConfig{}
	for id, name := range map[string]string{matching.ExtractStage: "procurementMatchExtract", matching.QueryStage: "procurementMatchQuery", matching.SelectStage: "procurementMatchSelect"} {
		cfg := c.LLMStages[name]
		k, e := stageKey(cfg)
		if e != nil {
			return nil, nil, e
		}
		if cfg.Provider != "openrouter" {
			return nil, nil, fmt.Errorf("invalid %s provider", name)
		}
		stages[id] = matching.StageConfig{Model: cfg.Model, Reasoning: cfg.Reasoning, MaxTokens: cfg.MaxTokens, Key: k}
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
	cfg := c.LLMStages[qualificationLLMStage]
	qualKey, err := stageKey(cfg)
	if err != nil {
		closeConn()
		return nil, nil, err
	}
	q, err := qualification.NewNeuralProxy(client, qualKey, qualification.NeuralSettings{Provider: cfg.Provider, Model: cfg.Model, Reasoning: cfg.Reasoning, MaxTokens: cfg.MaxTokens, CallTimeout: c.NeuralProxy.CallTimeout})
	if err != nil {
		closeConn()
		return nil, nil, err
	}
	httpClient := &http.Client{Timeout: 75 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
	docs := qualification.NewConverter(httpClient, endpoint, signer)
	pages := catalog.NewFetcher(source.NewPublicClientWithConns(30*time.Second, 250*time.Millisecond, max(c.Procurement.MatchingWorkers, 1)), "AI-Forge/1.0")
	selector := matching.Selector{Model: models, Index: index, Catalog: db, Pages: pages}
	v := procurement.MatchingVersions{Index: c.Search.Index, Qualification: q.Version(), Pipeline: matching.Digest(models.Version, index.SearchVersion(), "pricing-v1")}
	return procurement.NewMatchingManager(db, docs, models, selector, v), closeConn, nil
}
func matchingResultCommand(flags *Flags) *cobra.Command {
	var name, id, lot string
	cmd := &cobra.Command{Use: "matching-result", Short: "Read the current matching result for a procurement or lot", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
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
		mgr, close, err := newMatchingManager(cfg, flags.Logger(), crdb.New(flags.Logger(), db), nil)
		if err != nil {
			return err
		}
		defer close()
		res, err := mgr.GetMatching(cmd.Context(), entities.ProcurementKey{Source: name, ExternalID: id}, lot)
		if err != nil {
			return err
		}
		return json.NewEncoder(cmd.OutOrStdout()).Encode(res)
	}}
	cmd.Flags().StringVar(&name, "source", "", "Procurement source")
	cmd.Flags().StringVar(&id, "external-id", "", "Source procurement identifier")
	cmd.Flags().StringVar(&lot, "lot", "", "Admission lot identifier")
	return cmd
}
