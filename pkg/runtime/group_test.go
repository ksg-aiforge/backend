package runtime

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestGroupStopsOtherServicesWhenOneExits(t *testing.T) {
	errWorker := errors.New("worker exited")
	waiting := make(chan struct{})
	stopped := make(chan struct{})
	group, err := NewGroup(Services[Group](
		ServiceFunc(func(ctx context.Context) error {
			close(waiting)
			<-ctx.Done()
			close(stopped)
			return nil
		}),
		ServiceFunc(func(context.Context) error {
			<-waiting
			return errWorker
		}),
	))
	require.NoError(t, err)
	require.ErrorIs(t, group.Run(t.Context()), errWorker)
	<-stopped
}
