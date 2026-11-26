package worker

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source"
)

type pollFunc func(context.Context, string, entities.ProcurementPollMode) (bool, error)

func (f pollFunc) Poll(ctx context.Context, source string, mode entities.ProcurementPollMode) (bool, error) {
	return f(ctx, source, mode)
}

func TestPollerBacksOffThenResets(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		start := time.Now()
		var attempts []time.Duration
		failures := []error{
			context.DeadlineExceeded,
			&json.SyntaxError{},
			errors.New("restart transaction: SQLSTATE 40001"),
			&source.HTTPError{Status: 503, RetryAfter: 3 * time.Hour},
			nil,
			context.DeadlineExceeded,
		}
		manager := pollFunc(func(context.Context, string, entities.ProcurementPollMode) (bool, error) {
			idx := len(attempts)
			attempts = append(attempts, time.Since(start))
			if idx == len(failures) {
				cancel()
				return true, nil
			}

			return true, failures[idx]
		})
		const interval = 15 * time.Minute
		backoff := NewPollBackoff("fixture", interval)
		poller := NewPoller(manager, slog.New(slog.DiscardHandler), backoff, entities.ProcurementPollIncremental,
			interval)
		require.NoError(t, poller.Run(ctx))
		require.Equal(t, []time.Duration{
			0, 30 * time.Minute, 90 * time.Minute, 210 * time.Minute,
			390 * time.Minute, 405 * time.Minute, 435 * time.Minute,
		}, attempts)
	})
}

func TestPollBackoffIsSharedOnlyWithinSource(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const interval = 15 * time.Minute
		var calls []string
		manager := pollFunc(func(_ context.Context, id string, mode entities.ProcurementPollMode) (bool, error) {
			calls = append(calls, id+"/"+string(mode))
			if mode == entities.ProcurementPollReconcile {
				return false, nil
			}
			return true, context.DeadlineExceeded
		})
		log := slog.New(slog.DiscardHandler)
		shared := NewPollBackoff("fixture", interval)
		discovery := NewPoller(manager, log, shared, entities.ProcurementPollIncremental, interval)
		reconcile := NewPoller(manager, log, shared, entities.ProcurementPollReconcile, interval)
		other := NewPoller(
			manager, log, NewPollBackoff("other", interval), entities.ProcurementPollIncremental, interval,
		)
		require.Equal(t, 30*time.Minute, discovery.poll(t.Context()))
		require.Equal(t, 30*time.Minute, reconcile.poll(t.Context()))
		other.poll(t.Context())
		require.Equal(t, []string{"fixture/incremental", "other/incremental"}, calls)

		time.Sleep(30 * time.Minute)
		require.Equal(t, interval, reconcile.poll(t.Context()))
		require.Equal(t, time.Hour, discovery.poll(t.Context()))
		require.Equal(t, []string{
			"fixture/incremental", "other/incremental", "fixture/reconcile", "fixture/incremental",
		}, calls)
	})
}

func TestSourceErrorKeepsAgentRunning(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()

	var attempts atomic.Int32
	manager := pollFunc(func(context.Context, string, entities.ProcurementPollMode) (bool, error) {
		if attempts.Add(1) == 1 {
			return true, errors.New("temporary marketplace failure")
		}
		cancel()

		return true, nil
	})
	log := slog.New(slog.DiscardHandler)
	backoff := NewPollBackoff("fixture", time.Millisecond)
	service := NewPoller(manager, log, backoff, entities.ProcurementPollIncremental, time.Millisecond)
	require.NoError(t, service.Run(ctx))
	require.Equal(t, int32(2), attempts.Load())
}
