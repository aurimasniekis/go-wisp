package api

import (
	"context"
	"net/http"
	"net/url"
	"path"
	"slices"
	"sync"
	"time"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/auth/webapi"

	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/setup"
)

// An upload holds up to 21 MiB in the temporary folder for up to ten minutes,
// so only so many run at once: per account enough for two console tabs, which
// send three each (ui/src/lib/upload.ts), and in total 336 MiB of files.
const (
	uploadsPerAccount = 6
	uploadsInTotal    = 16
)

// errManyUploads says when to try again: an upload that ends gives its place back, and the page retries after this.
var errManyUploads = &apperr.Error{Code: apperr.CodeRateLimited,
	Message: "too many uploads are running: try again when one has finished", RetryAfter: 5 * time.Second}

// uploads counts the uploads that are running.
type uploads struct {
	mu        sync.Mutex
	total     int
	byAccount map[string]int
}

// take gives an account a place for an upload, to be given back with the
// function it returns; false when there is none.
func (u *uploads) take(account string) (func(), bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.total >= uploadsInTotal || u.byAccount[account] >= uploadsPerAccount {
		return nil, false
	}
	if u.byAccount == nil {
		u.byAccount = map[string]int{}
	}
	u.total++
	u.byAccount[account]++
	return func() {
		u.mu.Lock()
		defer u.mu.Unlock()
		u.total--
		if u.byAccount[account]--; u.byAccount[account] == 0 {
			delete(u.byAccount, account)
		}
	}, true
}

// admitUploads refuses an upload before its body is read: for an operator that
// doesn't exist, or with too many running. It goes after scoped and outside
// routeTimes, so a refused request keeps the server's usual times.
func (d *Deps) admitUploads(next http.Handler) http.Handler {
	running := &uploads{}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if pattern, _ := limitsFor(r); pattern != uploadPattern {
			next.ServeHTTP(w, r)
			return
		}
		operator, err := url.PathUnescape(path.Base(r.URL.EscapedPath()))
		if err == nil {
			err = d.knownOperator(r.Context(), operator)
		}
		if err != nil {
			writeProblem(w, r, err)
			return
		}
		p, _ := webapi.PrincipalFrom(r.Context())
		done, ok := running.take(p.UserID)
		if !ok {
			writeProblem(w, r, errManyUploads)
			return
		}
		// Deferred: a panic gives the place back too.
		defer done()
		next.ServeHTTP(w, r)
	})
}

// knownOperator refuses an operator the setup doesn't have.
func (d *Deps) knownOperator(ctx context.Context, id string) error {
	sd, err := setup.Load(ctx, d.DB)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(sd.Operators, func(o persona.Operator) bool { return o.ID == id }) {
		return errNotYours("operator", id)
	}
	return nil
}
