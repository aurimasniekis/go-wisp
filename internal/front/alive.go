package front

import (
	"context"
	"math"
	"time"
)

// AnyTime, given to Alive, says that the next message has no time it is due:
// only the limit of the whole turn holds until the session reports again.
const AnyTime = time.Duration(math.MaxInt64)

type aliveKey struct{}

// WithAlive returns a context whose turns report to alive what Alive is told.
func WithAlive(ctx context.Context, alive func(extra time.Duration)) context.Context {
	return context.WithValue(ctx, aliveKey{}, alive)
}

// Alive is how a Session says, during Turn and with Turn's context, that its
// process has just said something. A turn whose session stays silent for too
// long is cut. extra is how much longer than usual the next silence may last:
// a wait the process announced, or AnyTime when it can't tell.
func Alive(ctx context.Context, extra time.Duration) {
	if alive, ok := ctx.Value(aliveKey{}).(func(time.Duration)); ok {
		alive(extra)
	}
}
