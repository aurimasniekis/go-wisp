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
// service before its wait. With claude 2.1.317's usual 10 of them the longest
// silence measured between them was 48 s, and they took up to 328 s altogether;
// the Front's sessions make fewer (claude.maxRetries).
//
// messageLimit bounds all the tries of one turn together: the starts, the
// turns, the format retries and the advice, which alone could each use their
// own limit, half an hour in all. It holds a whole first try (a start and a
// turn) and leaves at least startLimit for what follows, and 4 minutes when
// the session was running: after a turn cut at its limit, that is still enough
// for claude to report a service that fails at once (about 20 seconds).
const (
	silenceLimit = 90 * time.Second
	turnLimit    = 6 * time.Minute
	startLimit   = 2 * time.Minute
	messageLimit = 10 * time.Minute
)

// errSilent cuts a turn whose process has said nothing for too long.
var errSilent = errors.New("front: the session is silent")

// errOutOfTime is the cause of a context that messageLimit ended.
var errOutOfTime = errors.New("front: the time for the message is up")

// ask runs one turn of the session, within turnLimit and what is left of
// mctx, the time for the message, and for as long as it is not silent for
// silenceLimit. ctx is the caller's.
func (f *Front) ask(ctx, mctx context.Context, text string) (Answer, error) {
	tctx, cancelTurn := context.WithTimeout(mctx, turnLimit)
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

// overran returns err, saying so when it is that the limit of lctx, or the
// time for the message, ran out while ctx still ran.
func overran(ctx, lctx context.Context, limit time.Duration, err error) error {
	if !errors.Is(lctx.Err(), context.DeadlineExceeded) {
		return err
	}
	what := fmt.Sprintf("no answer within %s", limit)
	if errors.Is(context.Cause(lctx), errOutOfTime) {
		what = fmt.Sprintf("the %s for the message ran out", messageLimit)
	}
	return noAnswer(ctx, what, err)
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
