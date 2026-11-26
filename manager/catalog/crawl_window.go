package catalog

import (
	"context"
	"sync"
	"time"
)

// failureWindow tracks the outcome of the most recent requests.
type failureWindow struct {
	mu         sync.Mutex
	results    []bool
	next       int
	filled     int
	failures   int
	minSamples int
}

func newFailureWindow(size int) *failureWindow {
	return &failureWindow{results: make([]bool, size), minSamples: min(size, 50)}
}

// record adds a result and reports whether the share of failures exceeds limit. A tripped window is cleared,
// so only one caller sees the trip and the next decision is made on fresh requests.
func (w *failureWindow) record(failed bool, limit float64) bool {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.filled == len(w.results) && w.results[w.next] {
		w.failures--
	}
	w.results[w.next] = failed
	if failed {
		w.failures++
	}
	w.next = (w.next + 1) % len(w.results)
	w.filled = min(w.filled+1, len(w.results))

	if w.filled < w.minSamples || float64(w.failures)/float64(w.filled) <= limit {
		return false
	}

	clear(w.results)
	w.next, w.filled, w.failures = 0, 0, 0

	return true
}

// gate holds every worker while the crawler is paused.
type gate struct {
	mu    sync.Mutex
	until time.Time
	now   func() time.Time
}

func (g *gate) pause(d time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.until = g.now().Add(d)
}

func (g *gate) remaining() time.Duration {
	g.mu.Lock()
	defer g.mu.Unlock()

	return max(0, g.until.Sub(g.now()))
}

// wait blocks until the pause is over and returns false when ctx ends first.
func (g *gate) wait(ctx context.Context) bool {
	for {
		left := g.remaining()
		if left <= 0 {
			return ctx.Err() == nil
		}
		if !sleep(ctx, left) {
			return false
		}
	}
}

// sleep waits for d and returns false when ctx ends first.
func sleep(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
