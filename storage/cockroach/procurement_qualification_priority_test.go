package cockroach

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestUrgentRetryAtOrdersByDeadline(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.November, 29, 12, 0, 0, 0, time.UTC)
	at := func(offset time.Duration) *time.Time {
		deadline := now.Add(offset)
		return &deadline
	}
	require.Equal(t, now, urgentRetryAt(nil, now), "no date: no priority")
	require.Equal(t, now, urgentRetryAt(at(-time.Hour), now), "an expired deadline is not rushed")
	require.Equal(t, now, urgentRetryAt(at(0), now))
	require.Equal(t, now, urgentRetryAt(at(urgentHorizon), now), "far deadlines wait in the ordinary order")
	require.Equal(t, now, urgentRetryAt(at(90*24*time.Hour), now))

	soon := urgentRetryAt(at(2*time.Hour), now)
	later := urgentRetryAt(at(5*24*time.Hour), now)
	far := urgentRetryAt(at(20*24*time.Hour), now)
	require.True(t, soon.Before(later), "the nearer deadline is claimed first")
	require.True(t, later.Before(far))
	require.True(t, far.Before(now))
	require.Equal(t, now.Add(-(urgentHorizon - 2*time.Hour)), soon)
}
