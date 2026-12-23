package front

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/claudefail"
)

// The limits on the model process: a process that hangs would otherwise keep
// the Front's lock, and with it every later message and note. A turn is
// normally seconds long, but claude retries an overloaded or unreachable
// service for about 3 minutes (10 retries, claude 2.1.317) before it says so,
// and the limit leaves it room to.
const (
	turnLimit  = 4 * time.Minute
	startLimit = 2 * time.Minute
)

// ask runs one turn of the session, within turnLimit.
func (f *Front) ask(ctx context.Context, text string) (Answer, error) {
	tctx, cancel := context.WithTimeout(ctx, turnLimit)
	defer cancel()
	a, err := f.session.Turn(tctx, text)
	return a, overran(ctx, tctx, turnLimit, err)
}

// overran returns err, saying so when it is that the limit of lctx ran out
// while ctx still ran: to the operator that is a service that can't be
// reached.
func overran(ctx, lctx context.Context, limit time.Duration, err error) error {
	if err == nil || ctx.Err() != nil || !errors.Is(lctx.Err(), context.DeadlineExceeded) {
		return err
	}
	if cause, _ := claudefail.Of(err); cause != claudefail.Other {
		return err // claude said why
	}
	return &claudefail.Error{Cause: claudefail.Service, Err: fmt.Errorf("no answer within %s: %w", limit, err)}
}
