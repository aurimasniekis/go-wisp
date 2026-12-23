package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/auth/webapi"

	"github.com/aurimasniekis/go-wisp/internal/accounts"
	"github.com/aurimasniekis/go-wisp/internal/conversation"
)

// access is what the caller may see: an admin every operator, an operator
// account its own (docs/console.md, "Accounts and sign-in"). The area
// permissions decide what the caller may do; this narrows it to operators.
// An account deleted since its request was authenticated is a 401.
func (d *Deps) access(ctx context.Context) (accounts.Access, error) {
	a, err := d.readAccess(ctx)
	return a, fail(err)
}

// readAccess is access with the error as writeProblem takes it.
func (d *Deps) readAccess(ctx context.Context) (accounts.Access, error) {
	if d.SignIn == nil {
		return accounts.Access{}, errNoSignIn
	}
	p, ok := webapi.PrincipalFrom(ctx)
	if !ok {
		return accounts.Access{}, nil
	}
	if d.accessing != nil {
		d.accessing()
	}
	a, err := d.SignIn.Accounts.AccessOf(ctx, p.UserID)
	// A deleted account reads as one that sees nothing: tell them apart. A
	// lookup that fails changes nothing.
	if err == nil && !a.All && len(a.Operators) == 0 {
		if _, err := d.SignIn.Accounts.UserByID(ctx, p.UserID); errors.Is(err, webapi.ErrNotFound) {
			return accounts.Access{}, apperr.New(apperr.CodeUnauthenticated, "sign in required")
		}
	}
	return a, err
}

// isOperator reports whether the caller's account is linked to the operator:
// an admin sees the others too, and doesn't speak for them.
func (d *Deps) isOperator(ctx context.Context, operator string) (bool, error) {
	p, ok := webapi.PrincipalFrom(ctx)
	if !ok || d.SignIn == nil {
		return false, nil
	}
	return d.SignIn.Accounts.Linked(ctx, p.UserID, operator)
}

// only is the operator filter for queries: nil for every operator.
func only(a accounts.Access) []string {
	if a.All {
		return nil
	}
	return a.Operators
}

// errNotYours hides what the caller may not see, as if it did not exist.
func errNotYours(what, id string) error {
	return apperr.New(apperr.CodeNotFound, "%s %q not found", what, id)
}

// seeConversation returns a conversation the caller may see.
func (d *Deps) seeConversation(ctx context.Context, id string) (conversation.Conversation, error) {
	c, err := conversation.Get(ctx, d.DB, id)
	if err != nil {
		return c, fail(err)
	}
	a, err := d.access(ctx)
	if err != nil {
		return c, err
	}
	if !a.Sees(c.Operator) {
		return conversation.Conversation{}, fail(errNotYours("conversation", id))
	}
	return c, nil
}

// scoped refuses requests under /playground/{operator}/, /chat/{operator}/,
// /attachments/{operator}/, /app/{operator}/ and /workers/{id} for operators
// the caller may not see. It runs after Authenticate.
func (d *Deps) scoped(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		operator, what, id, ok := d.operatorOf(r.URL.EscapedPath())
		if ok {
			a, err := d.readAccess(r.Context())
			if err != nil {
				writeProblem(w, r, err)
				return
			}
			// No operator's id has a slash, so nobody has one that does,
			// an administrator included.
			if !a.Sees(operator) || strings.Contains(operator, "/") {
				writeProblem(w, r, errNotYours(what, id))
				return
			}
			if strings.HasPrefix(r.URL.Path, Prefix+"/app/") {
				if err := d.appOperatorListed(r.Context(), a, operator); err != nil {
					writeProblem(w, r, err)
					return
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

// operatorOf finds the operator a path is about, if any. It takes the path as
// it was sent and reads it as the router does: split at "/" first, each
// segment unescaped after that. So an encoded slash stays part of its segment,
// and an encoded letter doesn't get a path past the check.
func (d *Deps) operatorOf(escaped string) (operator, what, id string, ok bool) {
	segs := strings.Split(escaped, "/")
	for i, s := range segs {
		if u, err := url.PathUnescape(s); err == nil {
			segs[i] = u
		}
	}
	prefix := strings.Split(Prefix, "/")
	if len(segs) <= len(prefix) || !slices.Equal(segs[:len(prefix)], prefix) {
		return "", "", "", false
	}
	parts := segs[len(prefix):]
	if len(parts) < 2 || parts[1] == "" {
		return "", "", "", false
	}
	switch parts[0] {
	case "playground", "chat", "attachments", "app":
		return parts[1], "operator", parts[1], true
	case "workers":
		if d.Workers == nil {
			return "", "", "", false
		}
		info, err := d.Workers.Get(parts[1])
		if err != nil {
			return "", "", "", false // the handler says it is not found
		}
		return info.Operator, "worker", parts[1], true
	}
	return "", "", "", false
}
