package catalog

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"git.limits.run/ksg/ai_forge/backend/cmd/ai-forge/app/agent"
	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/pkg/cockroach"
	cockroachStorage "git.limits.run/ksg/ai_forge/backend/storage/cockroach"
)

func newStatusCommand(flags *agent.Flags) *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Print the catalog crawl counters",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			config, err := loadConfig(flags.Config)
			if err != nil {
				return err
			}
			// The log goes to stdout as JSON; keep it quiet so the output stays readable.
			log := slog.New(slog.DiscardHandler)
			db, err := cockroach.New(cmd.Context(), config.Cockroach, log)
			if err != nil {
				return fmt.Errorf("connecting to storage: %w", err)
			}
			defer func() { _ = db.Close() }()

			return printStatus(cmd.Context(), cmd.OutOrStdout(), cockroachStorage.New(log, db))
		},
	}
}

func printStatus(ctx context.Context, out io.Writer, source counterSource) error {
	counters, err := source.Counters(ctx)
	if err != nil {
		return fmt.Errorf("reading catalog counters: %w", err)
	}

	if err = writeSummary(out, counters); err != nil {
		return err
	}
	encoded, err := json.MarshalIndent(newStatusJSON(counters), "", "  ")
	if err != nil {
		return fmt.Errorf("encoding catalog counters: %w", err)
	}
	_, err = fmt.Fprintf(out, "\n%s\n", encoded)
	if err != nil {
		return fmt.Errorf("writing catalog status: %w", err)
	}

	return nil
}

type statusJSON struct {
	Queued        map[int]int64    `json:"queued"`
	Leased        map[int]int64    `json:"leased"`
	GaveUp        map[int]int64    `json:"gave_up"`
	Errors        map[string]int64 `json:"errors"`
	Products      int64            `json:"products"`
	Priced        int64            `json:"priced"`
	Removed       int64            `json:"removed"`
	LastFetchedAt *time.Time       `json:"last_fetched_at"`
}

func newStatusJSON(c entities.CatalogCounters) statusJSON {
	return statusJSON{
		Queued: c.Queued, Leased: c.Leased, GaveUp: c.GaveUp, Errors: c.Errors, Products: c.Products,
		Priced: c.Priced, Removed: c.Removed, LastFetchedAt: c.LastFetchedAt,
	}
}

func writeSummary(out io.Writer, c entities.CatalogCounters) error {
	var share float64
	if live := c.Products - c.Removed; live > 0 {
		share = 100 * float64(c.Priced) / float64(live)
	}
	last := "never"
	if c.LastFetchedAt != nil {
		last = c.LastFetchedAt.UTC().Format(time.RFC3339)
	}

	const layout = "Products: %d (priced %d, %.1f%% of live; removed %d)\n" +
		"Last fetch: %s\nQueued: %s\nLeased: %s\nGave up: %s\nErrors: %s\n"
	_, err := fmt.Fprintf(out, layout, c.Products, c.Priced, share, c.Removed, last,
		byPriority(c.Queued), byPriority(c.Leased), byPriority(c.GaveUp), byReason(c.Errors))
	if err != nil {
		return fmt.Errorf("writing catalog status: %w", err)
	}

	return nil
}

func byPriority(values map[int]int64) string {
	if len(values) == 0 {
		return "0"
	}
	var parts []string
	for _, priority := range slices.Sorted(maps.Keys(values)) {
		parts = append(parts, fmt.Sprintf("p%d=%d", priority, values[priority]))
	}

	return strings.Join(parts, " ")
}

func byReason(values map[string]int64) string {
	if len(values) == 0 {
		return "none"
	}
	var parts []string
	for _, reason := range slices.Sorted(maps.Keys(values)) {
		parts = append(parts, fmt.Sprintf("%s=%d", reason, values[reason]))
	}

	return strings.Join(parts, " ")
}
