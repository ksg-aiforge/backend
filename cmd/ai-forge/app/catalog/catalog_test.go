package catalog

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

func TestOptionsDefaultsMatchTheSpec(t *testing.T) {
	options := newOptions()
	spacing, err := options.validate()
	require.NoError(t, err)
	require.Equal(t, 250*time.Millisecond, spacing)
	require.Equal(t, "https://store.softline.ru", options.BaseURL)
	require.Equal(t, 16, options.Workers)
	require.InDelta(t, 0.5, options.MaxFailureRatio, 0)
	require.Equal(t, 10*time.Minute, options.FailurePause)
	require.True(t, options.StoreRaw)
	require.False(t, options.Reseed)
	require.Equal(t, "auto", options.Seed)
	require.Contains(t, options.UserAgent, "https://git.limits.run/ksg/ai_forge")
	require.NotContains(t, options.UserAgent, "@")
}

func TestCommandParsesFlags(t *testing.T) {
	command := NewCommand("test")
	require.NoError(t, command.ParseFlags([]string{
		"--config", "/tmp/x.yaml", "--rps", "2", "--workers", "8", "--seed-limit", "50", "--reseed",
		"--store-raw=false", "--failure-pause", "30s", "--priority-vendors", "kaspersky,drweb", "--debug",
		"--seed", "off",
	}))

	for name, want := range map[string]string{
		"config": "/tmp/x.yaml", "rps": "2", "workers": "8", "seed-limit": "50", "reseed": "true",
		"store-raw": "false", "failure-pause": "30s", "priority-vendors": "kaspersky,drweb", "debug": "true",
		"max-failure-ratio": "0.5", "seed": "off", "base-url": "https://store.softline.ru",
	} {
		flag := command.Flags().Lookup(name)
		require.NotNil(t, flag, name)
		require.Equal(t, want, flag.Value.String(), name)
	}
}

func TestSubcommandsShareConfigFlagOnly(t *testing.T) {
	command := NewCommand("test")
	status, _, err := command.Find([]string{"status"})
	require.NoError(t, err)
	require.NoError(t, status.ParseFlags([]string{"--config", "/tmp/y.yaml"}))
	require.Equal(t, "/tmp/y.yaml", command.PersistentFlags().Lookup("config").Value.String())
	require.Error(t, status.ParseFlags([]string{"--rps", "1"}))

	feed, _, err := command.Find([]string{"feed"})
	require.NoError(t, err)
	require.NoError(t, feed.ParseFlags([]string{"--include-unpriced", "--limit", "10"}))
	require.Equal(t, "true", feed.Flags().Lookup("include-unpriced").Value.String())
	require.Equal(t, "10", feed.Flags().Lookup("limit").Value.String())
}

func TestOptionsRejectBadValues(t *testing.T) {
	for name, change := range map[string]func(*Options){
		"base url":      func(o *Options) { o.BaseURL = "ftp://x" },
		"no host":       func(o *Options) { o.BaseURL = "https://" },
		"rps":           func(o *Options) { o.RPS = 0 },
		"workers":       func(o *Options) { o.Workers = 0 },
		"failure ratio": func(o *Options) { o.MaxFailureRatio = 0 },
		"pause":         func(o *Options) { o.FailurePause = 0 },
		"seed limit":    func(o *Options) { o.SeedLimit = -1 },
		"user agent":    func(o *Options) { o.UserAgent = " " },
		"seed mode":     func(o *Options) { o.Seed = "sometimes" },
		"empty seed":    func(o *Options) { o.Seed = "" },
		"reseed off":    func(o *Options) { o.Seed, o.Reseed = "off", true },
	} {
		t.Run(name, func(t *testing.T) {
			options := newOptions()
			change(&options)
			_, err := options.validate()
			require.Error(t, err)
		})
	}
}

func TestSeedModesAreAccepted(t *testing.T) {
	for _, mode := range []string{"auto", "off", "only"} {
		options := newOptions()
		options.Seed = mode
		_, err := options.validate()
		require.NoError(t, err, mode)
	}

	options := newOptions()
	options.Seed, options.Reseed = "only", true
	_, err := options.validate()
	require.NoError(t, err)
}

func TestLogResumeReportsTheStoredQueue(t *testing.T) {
	var out bytes.Buffer
	log := slog.New(slog.NewTextHandler(&out, nil))

	logResume(context.Background(), log, fakeCounters{entities.CatalogCounters{
		Queued: map[int]int64{0: 5, 1: 100}, Leased: map[int]int64{1: 3}, Products: 42,
	}})

	require.Contains(t, out.String(), "resuming crawl: queued=105, leased=3, products=42")
}

func TestPriorityVendorsList(t *testing.T) {
	for input, want := range map[string][]string{
		"":                             nil,
		" , ,":                         nil,
		"kaspersky":                    {"kaspersky"},
		" Kaspersky, drweb ,,drweb ":   {"kaspersky", "drweb"},
		"astralinux,kripto-pro,yandex": {"astralinux", "kripto-pro", "yandex"},
	} {
		options := Options{PriorityVendors: input}
		require.Equal(t, want, options.vendors(), input)
	}
}

func writeConfig(t *testing.T, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "agent.yaml")
	require.NoError(t, os.WriteFile(path, []byte(text), 0o600))

	return path
}

func TestLoadConfigIgnoresProcurementAndSetsDefaults(t *testing.T) {
	config, err := loadConfig(writeConfig(t, `
cockroach: {host: 127.0.0.1, port: 26257, user: root, database: ai_forge, sslMode: disable}
s3: {endpoint: 127.0.0.1:9000, bucket: b}
procurement:
  sources: [{id: tektorg}, {id: tektorg}]
`))
	require.NoError(t, err)
	require.Equal(t, ":8081", config.Health.Address)
	require.Equal(t, ":9090", config.Metrics.Address)
	require.Equal(t, 60*time.Second, config.Cockroach.StatementTimeout)
	require.Equal(t, "b", config.S3.Bucket)
}

func TestLoadConfigRequiresCockroach(t *testing.T) {
	_, err := loadConfig(writeConfig(t, "s3: {endpoint: x, bucket: b}"))
	require.ErrorContains(t, err, "cockroach")

	_, err = loadConfig(filepath.Join(t.TempDir(), "missing.yaml"))
	require.Error(t, err)
}

type fakeCounters struct{ counters entities.CatalogCounters }

func (f fakeCounters) Counters(context.Context) (entities.CatalogCounters, error) {
	return f.counters, nil
}

func TestPrintStatusShowsSummaryAndJSON(t *testing.T) {
	last := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	var out bytes.Buffer
	err := printStatus(context.Background(), &out, fakeCounters{entities.CatalogCounters{
		Queued: map[int]int64{0: 5, 1: 100}, Errors: map[string]int64{"http_500": 2},
		Products: 10, Priced: 6, Removed: 2, LastFetchedAt: &last,
	}})
	require.NoError(t, err)

	text := out.String()
	require.Contains(t, text, "Products: 10 (priced 6, 75.0% of live; removed 2)")
	require.Contains(t, text, "Queued: p0=5 p1=100")
	require.Contains(t, text, "Errors: http_500=2")
	require.Contains(t, text, "2026-11-26T12:00:00Z")
	require.Contains(t, text, `"products": 10`)
}

func TestIndexConfigReadsProviderKeyFromSharedYAML(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	input := "cockroach: {}\nmeilisearch:\n  index: products\n  embedderKey: example"
	require.NoError(t, os.WriteFile(path, []byte(input), 0o600))
	config, err := loadConfig(path)
	require.NoError(t, err)
	require.Equal(t, "products", config.Search.Index)
	require.Equal(t, "example", config.Search.EmbedderKey)
}
