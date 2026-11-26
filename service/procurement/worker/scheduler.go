package worker

import (
	"context"
	"log/slog"
	"time"
)

type Scheduler struct {
	log       *slog.Logger
	operation string
	action    func(context.Context) error
	interval  time.Duration
}

func NewScheduler(
	log *slog.Logger, operation string, action func(context.Context) error, interval time.Duration,
) *Scheduler {

	return &Scheduler{log: log, operation: operation, action: action, interval: interval}
}

func (w *Scheduler) Run(ctx context.Context) error {
	timer := time.NewTimer(0)
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-timer.C:
			if err := w.action(ctx); err != nil && ctx.Err() == nil {
				w.log.WarnContext(ctx, w.operation, slog.Any("error", err))
			}
			timer.Reset(w.interval)
		}
	}
}
