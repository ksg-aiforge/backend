package runtime

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
)

type Group struct {
	log      *slog.Logger
	services []Service
}

func NewGroup(options ...Option[Group]) (*Group, error) {
	group := &Group{log: slog.Default()}
	for _, option := range options {
		if err := option.Apply(group); err != nil {
			return nil, fmt.Errorf("applying service group option: %w", err)
		}
	}

	return group, nil
}

func (g *Group) Apply(runtime *Runtime) error {
	runtime.services = append(runtime.services, g)
	return nil
}

// Run cancels peer services when one exits, then waits for them to drain.
func (g *Group) Run(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var tasks sync.WaitGroup
	errs := make([]error, len(g.services))
	g.log.DebugContext(ctx, "starting service group", slog.Int("services", len(g.services)))

	for i, service := range g.services {
		tasks.Go(func() {
			defer cancel()
			errs[i] = service.Run(ctx)
		})
	}

	tasks.Wait()

	return errors.Join(errs...) //nolint:wrapcheck // Preserve all service errors.
}
