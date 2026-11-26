package runtime

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"
)

// Service runs until it completes or its context is cancelled.
type Service interface {
	Run(context.Context) error
}

// ServiceFunc adapts a function to Service.
type ServiceFunc func(context.Context) error

func (f ServiceFunc) Run(ctx context.Context) error {
	return f(ctx)
}

// ServeHTTP drains requests before returning from service shutdown.
func ServeHTTP(ctx context.Context, server *http.Server) error {
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	drained := make(chan error, 1)
	go func() {
		<-runCtx.Done()
		drainCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer stop()

		err := server.Shutdown(drainCtx)
		if err != nil {
			err = errors.Join(err, server.Close())
		}

		drained <- err
	}()

	err := server.ListenAndServe()
	cancel()
	shutdownErr := <-drained

	if shutdownErr != nil {
		return fmt.Errorf("shutting down HTTP server: %w", shutdownErr)
	}

	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("listening on %s: %w", server.Addr, err)
	}

	return nil
}
