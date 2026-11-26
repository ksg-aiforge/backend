package worker

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source"
)

type PollManager interface {
	Poll(context.Context, string, entities.ProcurementPollMode) error
	ScheduleDue(context.Context, string) error
}

type Poller struct {
	manager  PollManager
	log      *slog.Logger
	source   string
	mode     entities.ProcurementPollMode
	interval time.Duration
}

func NewPoller(
	manager PollManager, log *slog.Logger, source string, mode entities.ProcurementPollMode, interval time.Duration,
) *Poller {

	return &Poller{manager: manager, log: log, source: source, mode: mode, interval: interval}
}

func (p *Poller) Run(ctx context.Context) error {
	delay := time.Duration(0)
	if p.mode == entities.ProcurementPollReconcile {
		delay = p.interval
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-timer.C:
			timer.Reset(p.poll(ctx))
		}
	}
}

func (p *Poller) poll(ctx context.Context) time.Duration {
	delay := p.interval
	if err := p.manager.Poll(ctx, p.source, p.mode); err != nil && ctx.Err() == nil {
		p.log.WarnContext(ctx, "marketplace poll failed", slog.String("source", p.source), slog.Any("error", err))

		var peer *source.HTTPError
		if errors.As(err, &peer) {
			delay = max(delay, peer.RetryAfter)
		}
	}

	if p.mode == entities.ProcurementPollIncremental {
		if err := p.manager.ScheduleDue(ctx, p.source); err != nil && ctx.Err() == nil {
			p.log.WarnContext(ctx, "scheduling procurement refresh failed",
				slog.String("source", p.source), slog.Any("error", err))
		}
	}

	return delay
}
