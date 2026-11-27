package matching

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	proxy "git.limits.run/ksg/ai_forge/backend/gen/proxy/v1"
)

func TestRetryDisposition(t *testing.T) {
	s, err := status.New(codes.Internal, "provider").
		WithDetails(&proxy.ProxyError{Category: proxy.Category_CATEGORY_AUTH, Retryable: true})
	require.NoError(t, err)
	require.False(t, retryRPC(s.Err()))
	require.True(t, retryRPC(status.Error(codes.Unavailable, "down")))
	require.False(t, retryRPC(errors.New("schema rejected")))
}
func TestPromptSchemaRejectsMissingQuery(t *testing.T) {
	spec, err := loadPrompt(QueryStage)
	require.NoError(t, err)
	require.Error(t, spec.validate([]byte(`{"specific":"renewal"}`)))
	require.NoError(t, spec.validate([]byte(`{"specific":"renewal","broad":"software"}`)))
}

func TestSessionWaitRespectsCancellationAndOtherLots(t *testing.T) {
	var gate sessionGate
	first, err := gate.acquire(t.Context(), "lot-a")
	require.NoError(t, err)
	other, err := gate.acquire(t.Context(), "lot-b")
	require.NoError(t, err)
	other(true)
	cancelCtx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = gate.acquire(cancelCtx, "lot-a")
	require.ErrorIs(t, err, context.Canceled)
	first(false)
	next, err := gate.acquire(t.Context(), "lot-a")
	require.NoError(t, err)
	next(true)
}
