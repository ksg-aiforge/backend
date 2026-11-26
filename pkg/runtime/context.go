package runtime

import "context"

// NewContext lets the runtime control cancellation while retaining context values.
func NewContext(parent context.Context) (context.Context, context.CancelFunc) {
	return context.WithCancel(context.WithoutCancel(parent))
}
