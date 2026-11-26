package worker

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source"
)

type PollManager interface {
	Poll(context.Context, string, entities.ProcurementPollMode) (bool, error)
}

const maxPollBackoff = 2 * time.Hour

// PollBackoff is shared by the pollers for one marketplace.
type PollBackoff struct {
	source   string
	interval time.Duration
	mu       sync.Mutex
	running  bool
	delay    time.Duration
	until    time.Time
}

func NewPollBackoff(source string, interval time.Duration) *PollBackoff {
	return &PollBackoff{source: source, interval: interval}
}

func (b *PollBackoff) begin(now time.Time) (time.Duration, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()

	if wait := b.until.Sub(now); wait > 0 || b.running {
		return wait, false
	}
	b.running = true
	return 0, true
}

func (b *PollBackoff) finish(now time.Time, performed bool, err error) time.Duration {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.running = false

	if err == nil {
		if performed {
			b.delay = 0
			b.until = time.Time{}
		}
		return 0
	}

	limit := max(b.interval, maxPollBackoff)
	b.delay = max(b.delay, b.interval)
	b.delay += min(b.delay, limit-b.delay)
	delay := b.delay
	var peer *source.HTTPError
	if errors.As(err, &peer) {
		delay = max(delay, peer.RetryAfter)
	}
	b.until = now.Add(delay)

	return delay
}

type Poller struct {
	manager  PollManager
	log      *slog.Logger
	backoff  *PollBackoff
	mode     entities.ProcurementPollMode
	interval time.Duration
}

func NewPoller(
	manager PollManager,
	log *slog.Logger,
	backoff *PollBackoff,
	mode entities.ProcurementPollMode,
	interval time.Duration,
) *Poller {

	return &Poller{manager: manager, log: log, backoff: backoff, mode: mode, interval: interval}
}

func (p *Poller) Run(ctx context.Context) error {
	timer := time.NewTimer(0)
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
	if wait, ready := p.backoff.begin(time.Now()); !ready {
		return max(p.interval, wait)
	}
	performed, err := p.manager.Poll(ctx, p.backoff.source, p.mode)
	if ctx.Err() != nil {
		p.backoff.finish(time.Now(), false, nil)
		return p.interval
	}
	delay := max(p.interval, p.backoff.finish(time.Now(), performed, err))
	if err != nil {
		p.log.WarnContext(
			ctx, "marketplace poll failed",
			slog.String("source", p.backoff.source), slog.String("mode", string(p.mode)),
			slog.Duration("next_attempt_in", delay), slog.Any("error", err),
		)
	}

	return delay
}
