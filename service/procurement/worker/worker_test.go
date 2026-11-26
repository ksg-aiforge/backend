package worker

import (
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

type pollFunc func(context.Context, string, entities.ProcurementPollMode) error

func (f pollFunc) Poll(ctx context.Context, source string, mode entities.ProcurementPollMode) error {
	return f(ctx, source, mode)
}

func TestSourceErrorKeepsAgentRunning(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()

	var attempts atomic.Int32
	manager := pollFunc(func(context.Context, string, entities.ProcurementPollMode) error {
		if attempts.Add(1) == 1 {
			return errors.New("temporary marketplace failure")
		}
		cancel()

		return nil
	})
	log := slog.New(slog.DiscardHandler)
	service := NewPoller(manager, log, "fixture", entities.ProcurementPollIncremental, time.Millisecond)
	require.NoError(t, service.Run(ctx))
	require.Equal(t, int32(2), attempts.Load())
}
