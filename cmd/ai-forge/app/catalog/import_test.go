package catalog

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
	catalogsvc "git.limits.run/ksg/ai_forge/backend/service/catalog"
)

func TestImportCommandRegistersSeedModes(t *testing.T) {
	command, _, err := NewCommand("test").Find([]string{"import"})
	require.NoError(t, err)
	require.Equal(t, "import", command.Name())
	require.NotNil(t, command.Flag("config"))
	require.Equal(t, seedAuto, command.Flag("seed").DefValue)
}

func TestImportStopsOnPartialOrEmptySitemap(t *testing.T) {
	seedErr := errors.New("second sitemap failed")
	for _, err := range []error{nil, seedErr} {
		work := importWork{
			seed: func(context.Context) (catalogsvc.SeedReport, error) {
				if err != nil {
					return catalogsvc.SeedReport{Files: 1, Inserted: 7}, err
				}
				return catalogsvc.SeedReport{}, nil
			},
		}
		got := work.run(t.Context(), seedAuto, &bytes.Buffer{})
		if err == nil {
			require.ErrorContains(t, got, "no product sitemap")
		} else {
			require.ErrorIs(t, got, err)
		}
	}
}

func TestImportSeedModesAndReport(t *testing.T) {
	for _, mode := range []string{seedAuto, seedOff, seedOnly} {
		t.Run(mode, func(t *testing.T) {
			var calls []string
			var output bytes.Buffer
			work := importWork{
				seed: func(context.Context) (catalogsvc.SeedReport, error) {
					calls = append(calls, "seed")
					return catalogsvc.SeedReport{Files: 1, Inserted: 7}, nil
				},
				crawl: func(context.Context) error {
					calls = append(calls, "crawl")
					return nil
				},
				counters: importCounters(func(context.Context) (entities.CatalogCounters, error) {
					calls = append(calls, "count")
					return entities.CatalogCounters{Products: 11, Errors: map[string]int64{"redirected": 2}}, nil
				}),
			}
			require.NoError(t, work.run(t.Context(), mode, &output))
			wantCalls, inserted := map[string]string{seedAuto: "seed,crawl,count", seedOff: "crawl,count", seedOnly: "seed,count"}[mode], 7
			if mode == seedOff {
				inserted = 0
			}
			require.Equal(t, wantCalls, strings.Join(calls, ","))
			want := `{"seeded_urls":7,"queued":null,"leased":null,"gave_up":null,"errors":{"redirected":2},"products":11,"priced":0,"removed":0,"last_fetched_at":null}`
			if inserted == 0 {
				want = strings.Replace(want, `"seeded_urls":7`, `"seeded_urls":0`, 1)
			}
			require.JSONEq(t, want, output.String())
		})
	}
}

func TestImportPropagatesFinalCounterError(t *testing.T) {
	want := errors.New("cannot read counters")
	work := importWork{
		crawl: func(context.Context) error { return nil },
		counters: importCounters(func(context.Context) (entities.CatalogCounters, error) {
			return entities.CatalogCounters{}, want
		}),
	}
	require.ErrorIs(t, work.run(t.Context(), seedOff, &bytes.Buffer{}), want)
}

type importCounters func(context.Context) (entities.CatalogCounters, error)

func (f importCounters) Counters(ctx context.Context) (entities.CatalogCounters, error) {
	return f(ctx)
}
