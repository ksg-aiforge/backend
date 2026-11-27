package catalog

import (
	"errors"
	"strings"

	"github.com/spf13/cobra"

	"git.limits.run/ksg/ai_forge/backend/cmd/ai-forge/app/agent"
	manager "git.limits.run/ksg/ai_forge/backend/manager/catalog"
	"git.limits.run/ksg/ai_forge/backend/pkg/cockroach"
	crdb "git.limits.run/ksg/ai_forge/backend/storage/cockroach"
	meili "git.limits.run/ksg/ai_forge/backend/storage/meilisearch"
)

func newSearchIndexCommand(f *agent.Flags) *cobra.Command {
	return &cobra.Command{
		Use:   "search-index",
		Short: "Rebuild the configured search index from active catalog products",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := loadConfig(f.Config)
			if err != nil {
				return err
			}
			if c.Procurement.MatchingWorkers != 0 {
				return errors.New("stop matching workers before rebuilding the index")
			}
			if c.Search == nil {
				return errors.New("meilisearch configuration required")
			}
			providerKey := strings.TrimSpace(c.Search.EmbedderKey)
			if providerKey == "" {
				return errors.New("meilisearch.embedderKey is required for indexing")
			}
			key, err := meili.ReadKey(c.Search.IndexKeyFile)
			if err != nil {
				return err
			}
			index, err := meili.New(*c.Search, key)
			if err != nil {
				return err
			}
			db, err := cockroach.New(cmd.Context(), c.Cockroach, f.Logger())
			if err != nil {
				return err
			}
			defer db.Close()
			return manager.BuildSearchIndex(cmd.Context(), crdb.New(f.Logger(), db), index, c.Search.Index, providerKey)
		},
	}
}
