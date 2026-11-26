package runtime

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"
)

var ErrInterrupted = errors.New("shutdown timeout exceeded")

type Runtime struct {
	log      *slog.Logger
	timeout  time.Duration
	services []Service
}

func NewRuntime(options ...Option[Runtime]) (*Runtime, error) {
	run := &Runtime{
		log:     slog.Default(),
		timeout: 30 * time.Second,
	}

	for _, option := range options {
		if err := option.Apply(run); err != nil {
			return nil, fmt.Errorf("applying runtime option: %w", err)
		}
	}

	return run, nil
}

// Run waits for shutdown and bounds how long services can take to stop.
func (r *Runtime) Run(ctx context.Context) error {
	runCtx, cancel := NewContext(ctx)
	defer cancel()

	group := &Group{log: r.log, services: r.services}
	done := make(chan error, 1)
	go func() {
		done <- group.Run(runCtx)
	}()

	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		r.log.InfoContext(ctx, "shutting down runtime")
		cancel()
	}

	timer := time.NewTimer(r.timeout)
	defer timer.Stop()

	select {
	case err := <-done:
		return err
	case <-timer.C:
		return ErrInterrupted
	}
}
