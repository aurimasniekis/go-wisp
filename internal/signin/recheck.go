package signin

import (
	"context"
	"errors"
	"net/http"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/auth/rbac"
	"github.com/aurimasniekis/go-x/auth/session"
	"github.com/aurimasniekis/go-x/auth/token"
	"github.com/aurimasniekis/go-x/auth/webapi"

	"github.com/aurimasniekis/go-wisp/internal/accounts"
)

// Recheck runs Guard's checks again on a request Guard let in, for a stream
// that is still open, and returns the account's id. The error is coded
// unauthenticated when the credential no longer holds, forbidden when it lacks
// the permission, and anything else when it could not be checked. Unlike a new
// request it writes nothing. It never extends a session, for an open stream
// must not keep one alive, and it doesn't record a token's use: that write
// waits for the database's write lock, and a long wait would end a stream that
// holds.
func (s *Service) Recheck(r *http.Request, perm rbac.Permission) (string, error) {
	if p, ok := webapi.PrincipalFrom(r.Context()); ok && p.FromToken() {
		return s.recheckToken(r, p.TokenID, perm)
	}
	return s.recheckSession(r, perm)
}

func (s *Service) recheckToken(r *http.Request, id string, perm rbac.Permission) (string, error) {
	ctx := r.Context()
	rec, err := s.tokens.ValidateID(ctx, id)
	if errors.Is(err, token.ErrInvalid) || (err == nil && !rec.AllowsAddr(clientIP(r))) {
		return "", apperr.New(apperr.CodeUnauthenticated, "invalid or expired token")
	}
	if err != nil {
		return "", err
	}
	if err := s.stillThere(ctx, rec.OwnerID); err != nil {
		return "", err
	}
	// As webapi.Bearer: the token's scope, capped by what its owner may do now.
	return rec.OwnerID, permitted(rbac.Cap(s.rbac.Permissions(rec.OwnerID, accounts.Domain), rec.Scope.Permissions), perm)
}

func (s *Service) recheckSession(r *http.Request, perm rbac.Permission) (string, error) {
	value, ok := s.cookie().Value(r)
	if !ok {
		return "", apperr.New(apperr.CodeUnauthenticated, "sign in required")
	}
	ses, err := s.sessions.Validate(r.Context(), value)
	if errors.Is(err, session.ErrUnauthorized) || (err == nil && ses.Limited) {
		return "", apperr.New(apperr.CodeUnauthenticated, "sign in required")
	}
	if err != nil {
		return "", err
	}
	if err := s.stillThere(r.Context(), ses.UserID); err != nil {
		return "", err
	}
	return ses.UserID, permitted(s.rbac.Permissions(ses.UserID, accounts.Domain), perm)
}

func (s *Service) stillThere(ctx context.Context, id string) error {
	_, err := s.Accounts.UserByID(ctx, id)
	if errors.Is(err, webapi.ErrNotFound) {
		return apperr.New(apperr.CodeUnauthenticated, "sign in required")
	}
	return err
}

func permitted(held []rbac.Permission, perm rbac.Permission) error {
	if !rbac.Covers(held, []rbac.Permission{perm}) {
		return apperr.New(apperr.CodeForbidden, "you do not have permission for this")
	}
	return nil
}
