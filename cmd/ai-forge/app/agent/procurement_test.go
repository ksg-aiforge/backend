package agent

import (
	"context"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/pkg/runtime"
)

func TestAllSourcesRegistered(t *testing.T) {
	ids := []string{
		"tektorg",
		"mosreg",
		"clickmarket",
		"sberb2b",
		"bidzaar",
		"roseltorg",
		"fabrikant",
		"rts",
		"b2bcenter",
	}
	for _, id := range ids {
		t.Run(id, func(t *testing.T) {
			result, err := newSource(SourceConfig{ID: id})
			require.NoError(t, err)
			require.NotNil(t, result)
		})
	}
}

func TestAgentRequiresEverySourceByDefault(t *testing.T) {
	partial := ProcurementConfig{Sources: []SourceConfig{{ID: "tektorg"}}}
	require.ErrorContains(t, validateSources(partial), "all eight required sources")
	partial.AllowPartialSources = true
	require.NoError(t, validateSources(partial))
}

func TestAgentTreatsB2BCenterAsOptional(t *testing.T) {
	required := []string{"tektorg", "mosreg", "clickmarket", "sberb2b", "bidzaar", "roseltorg", "fabrikant", "rts"}
	config := ProcurementConfig{}
	for _, id := range required {
		config.Sources = append(config.Sources, SourceConfig{ID: id})
	}
	require.NoError(t, validateSources(config))

	config.Sources = append(config.Sources, SourceConfig{ID: "b2bcenter"})
	require.NoError(t, validateSources(config))

	config.Sources = config.Sources[1:]
	require.ErrorContains(t, validateSources(config), "all eight required sources")

	config.Sources = append(config.Sources, SourceConfig{ID: "unknown"})
	require.ErrorContains(t, validateSources(config), "unknown procurement source")
}

type concurrentTasks struct {
	started atomic.Int32
	first   chan struct{}
	second  chan struct{}
}

func (c *concurrentTasks) ProcessNext(ctx context.Context, _ entities.ProcurementStage) (bool, error) {
	switch c.started.Add(1) {
	case 1:
		close(c.first)
		<-ctx.Done()
	case 2:
		<-c.first
		close(c.second)
	}

	return false, nil
}

func TestSlowAttachmentDoesNotBlockAnotherWorker(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()

	fake := &concurrentTasks{first: make(chan struct{}), second: make(chan struct{})}
	log := slog.New(slog.DiscardHandler)
	services := procurementWorkers(ProcurementConfig{AttachmentWorkers: 2}, fake, log)
	group, err := runtime.NewGroup(runtime.Services[runtime.Group](services...))
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() { done <- group.Run(ctx) }()

	select {
	case <-fake.second:
	case <-ctx.Done():
		t.Fatal("another attachment job could not start")
	}
	cancel()
	require.NoError(t, <-done)
}
