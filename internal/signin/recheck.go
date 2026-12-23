package signin

import (
	"context"
	"errors"
	"net/http"
	"net/netip"
	"time"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/auth/rbac"
	"github.com/aurimasniekis/go-x/auth/session"
	"github.com/aurimasniekis/go-x/auth/token"
	"github.com/aurimasniekis/go-x/auth/webapi"

	"github.com/aurimasniekis/go-wisp/internal/accounts"
	"github.com/aurimasniekis/go-wisp/internal/secrets"
)

// Recheck runs Guard's checks on a request again, for a stream that is still
// open, and returns the account's id. The error is coded unauthenticated when
// the credential no longer holds, forbidden when it lacks the permission, and
// anything else when it could not be checked. Unlike a new request it writes
// nothing. It never extends a session, for an open stream must not keep one
// alive, and it doesn't record a token's use: that write waits for the
// database's write lock, and a long wait would end a stream that holds.
func (s *Service) Recheck(r *http.Request, perm rbac.Permission) (string, error) {
	if r.Header.Get("Authorization") == "" {
		return s.recheckSession(r, perm)
	}
	api := s.checks
	var account string
	res := &discard{header: http.Header{}}
	api.Bearer()(api.RequirePermission(perm)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		p, _ := webapi.PrincipalFrom(r.Context())
		account = p.UserID
	}))).ServeHTTP(res, r)
	switch {
	case account != "":
		return account, nil
	case res.status == http.StatusUnauthorized:
		return "", apperr.New(apperr.CodeUnauthenticated, "invalid or expired token")
	case res.status == http.StatusForbidden:
		return "", apperr.New(apperr.CodeForbidden, "you do not have permission for this")
	default:
		return "", apperr.New(apperr.CodeInternal, "the token could not be checked (status %d)", res.status)
	}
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
	if !rbac.Covers(s.rbac.Permissions(ses.UserID, accounts.Domain), []rbac.Permission{perm}) {
		return "", apperr.New(apperr.CodeForbidden, "you do not have permission for this")
	}
	return ses.UserID, nil
}

func (s *Service) stillThere(ctx context.Context, id string) error {
	_, err := s.Accounts.UserByID(ctx, id)
	if errors.Is(err, webapi.ErrNotFound) {
		return apperr.New(apperr.CodeUnauthenticated, "sign in required")
	}
	return err
}

// unrecorded is a token store that leaves the tokens' last use alone.
type unrecorded struct{ token.Store[webapi.TokenScope] }

func (unrecorded) Touch(context.Context, string, time.Time, netip.Addr, time.Time) error { return nil }

// checker is the sign-in API Recheck reads tokens with: the same checks as
// the guard's, over a store that isn't written. It needs no Reload: the
// accounts and grants it reads are those of the guard's.
func (s *Service) checker(store token.Store[webapi.TokenScope], newID func() string) (*webapi.API, error) {
	tokens, err := token.NewManager(TokenFormat, token.Store[webapi.TokenScope](unrecorded{store}),
		token.WithHasher(s.cfg.Keyring.Hasher(secrets.PurposeToken)), token.WithClock(s.cfg.Now), token.WithIDFunc(newID))
	if err != nil {
		return nil, err
	}
	return webapi.New(webapi.Config{PublicURL: s.cfg.PublicURL, Users: s.Accounts, Sessions: s.sessions, RBAC: s.rbac,
		Domain: accounts.Domain, RecoveryKey: s.recovery, Hasher: s.Hasher, Tokens: tokens},
		webapi.WithPrefix(s.cfg.Prefix), webapi.WithCookie(s.cookie()), webapi.WithClientIP(clientIP),
		webapi.WithClock(s.cfg.Now), webapi.WithLogger(s.cfg.Log))
}

// discard takes the answer of a check: only its status says something.
type discard struct {
	header http.Header
	status int
}

func (d *discard) Header() http.Header         { return d.header }
func (d *discard) Write(b []byte) (int, error) { return len(b), nil }
func (d *discard) WriteHeader(status int)      { d.status = status }
