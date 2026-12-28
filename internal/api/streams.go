package api

import (
	"context"
	"net/http"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/accounts"
	"github.com/aurimasniekis/go-wisp/internal/signin"
)

// whileAllowed serves one of the console's event streams for as long as a new
// request for it would be let in: it repeats those checks as often as the app's
// stream does (appStreamCheck) and closes the stream when one fails. The page
// then connects again by itself, and that request gets the answer: a new
// session goes on where the stream was, another is refused.
func (d *Deps) whileAllowed(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if d.SignIn == nil {
			next(w, r)
			return
		}
		// A worker that wisp drops keeps the operator it had.
		operator, what, id, scoped := d.operatorOf(r.URL.EscapedPath())
		allowed := d.streamAllowed(r, signin.AreaPermission(Prefix)(r), func(_ context.Context, acc accounts.Access) error {
			if scoped && !acc.Sees(operator) {
				return errNotYours(what, id)
			}
			return nil
		})
		ctx, cancel := context.WithCancel(r.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			beat := time.NewTicker(or(d.appStreams.check, appStreamCheck))
			defer beat.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-beat.C:
				}
				if allowed(ctx) != nil && ctx.Err() == nil {
					// A write that a stalled client blocks doesn't see the context.
					_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(appStreamLastWrite))
					cancel()
					return
				}
			}
		}()
		// Also when the handler panics: nothing may use w after it.
		defer func() {
			cancel()
			<-done
		}()
		next(w, r.WithContext(ctx))
	}
}
