package front

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/claudefail"
)

// The limits on the model process: a process that hangs would otherwise keep
// the Front's lock, and with it every later message and note. A session
// reports each message of its process (Alive), and claude says when it is
// about to wait: it reports each retry of an overloaded or unreachable
// service (10 of them, claude 2.1.317) before its wait. The longest silence
// measured between them was 48 s, and they took up to 328 s altogether, which
// the limit of the whole turn leaves room for.
const (
	silenceLimit = 90 * time.Second
	turnLimit    = 6 * time.Minute
	startLimit   = 2 * time.Minute
)

// errSilent cuts a turn whose process has said nothing for too long.
var errSilent = errors.New("front: the session is silent")

// ask runs one turn of the session, within turnLimit and for as long as it
// is not silent for silenceLimit.
func (f *Front) ask(ctx context.Context, text string) (Answer, error) {
	tctx, cancelTurn := context.WithTimeout(ctx, turnLimit)
	defer cancelTurn()
	sctx, cut := context.WithCancelCause(tctx)
	defer cut(nil)
	silence := time.AfterFunc(silenceLimit, func() { cut(errSilent) })
	defer silence.Stop()
	a, err := f.session.Turn(WithAlive(sctx, func(extra time.Duration) {
		silence.Reset(silenceLimit + min(extra, turnLimit))
	}), text)
	if errors.Is(context.Cause(sctx), errSilent) {
		return a, noAnswer(ctx, "silent for too long", err)
	}
	return a, overran(ctx, tctx, turnLimit, err)
}

// overran returns err, saying so when it is that the limit of lctx ran out
// while ctx still ran.
func overran(ctx, lctx context.Context, limit time.Duration, err error) error {
	if !errors.Is(lctx.Err(), context.DeadlineExceeded) {
		return err
	}
	return noAnswer(ctx, fmt.Sprintf("no answer within %s", limit), err)
}

// noAnswer returns err, which a cut for what brought about, as a
// claudefail.NoAnswer unless the session said why it failed. A turn that ctx
// ended is left as it is.
func noAnswer(ctx context.Context, what string, err error) error {
	if err == nil || ctx.Err() != nil {
		return err
	}
	if cause, _ := claudefail.Of(err); cause != claudefail.Other {
		return err // claude said why
	}
	// err can read as a cancellation, which this is not.
	return &claudefail.Error{Cause: claudefail.NoAnswer, Err: fmt.Errorf("%s: %w (%v)", what, context.DeadlineExceeded, err)}
}
