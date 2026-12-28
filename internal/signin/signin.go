// Package signin is the console's sign-in (docs/console.md, "Accounts and
// sign-in"): go-x auth/webapi over the accounts table and go-x auth/sqlstore,
// with the keyring digesting session and API tokens and sealing TOTP secrets.
// It serves the sign-in endpoints and guards the console's API.
package signin

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/auth/oidc"
	"github.com/aurimasniekis/go-x/auth/password"
	"github.com/aurimasniekis/go-x/auth/rbac"
	"github.com/aurimasniekis/go-x/auth/session"
	"github.com/aurimasniekis/go-x/auth/sqlstore"
	"github.com/aurimasniekis/go-x/auth/token"
	"github.com/aurimasniekis/go-x/auth/webapi"
	"github.com/aurimasniekis/go-x/httpmw"
	"github.com/aurimasniekis/go-x/keyring"
	"github.com/aurimasniekis/go-x/ratelimit"
	"github.com/aurimasniekis/go-x/ulid"

	"github.com/aurimasniekis/go-wisp/internal/accounts"
	"github.com/aurimasniekis/go-wisp/internal/secrets"
	"github.com/aurimasniekis/go-wisp/internal/store"
)

// TokenFormat is the API tokens' format: wisp_at_….
var TokenFormat = token.MustFormat("wisp", "at")

// Config configures the sign-in service.
type Config struct {
	DB      *store.DB
	Keyring *keyring.Keyring
	// PublicURL is the origin the console is served from.
	PublicURL string
	// Prefix is where the sign-in endpoints are mounted, such as
	// "/api/v1/auth".
	Prefix string
	// Dev lets pages on a loopback alias of PublicURL in (localhost for
	// 127.0.0.1).
	Dev bool
	// SSO loads the stored SSO providers and sign_in settings; nil: no SSO.
	SSO func(ctx context.Context) (SSO, error)
	// Lookup gives a secret's value (the providers' client secrets).
	Lookup func(name string) string
	Log    *slog.Logger
	// Audit records sign-in events (logins, second factor, sessions,
	// tokens, SSO); nil records none.
	Audit *audit.Recorder
	// Now replaces time.Now (tests).
	Now func() time.Time
}

// Service is the sign-in service. It is safe for concurrent use.
type Service struct {
	cfg      Config
	Accounts *accounts.Store
	Hasher   *password.Hasher
	rbac     *rbac.Engine
	sessions *session.Manager
	tokens   *token.Manager[webapi.TokenScope]
	backoff  *ratelimit.Backoff
	recovery []byte
	api      atomic.Pointer[webapi.API]
	ssoErr   atomic.Pointer[string]
	// oidcOpts are added to the OIDC client's options (tests).
	oidcOpts []oidc.Option
}

// New builds the service.
func New(ctx context.Context, cfg Config) (*Service, error) {
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Keyring == nil {
		return nil, errors.New("signin: a keyring is needed (set a key-encryption key)")
	}
	if _, err := url.Parse(cfg.PublicURL); err != nil || cfg.PublicURL == "" {
		return nil, fmt.Errorf("signin: public URL %q: %v", cfg.PublicURL, err)
	}
	s := &Service{cfg: cfg, Accounts: accounts.New(cfg.DB), Hasher: &password.Hasher{}}
	var err error
	if s.rbac, err = rbac.New(ctx, accounts.Policy, s.Accounts, rbac.WithLogger(cfg.Log)); err != nil {
		return nil, fmt.Errorf("signin: rbac: %w", err)
	}
	// Session and token IDs keep the form 0.1.0 stored, a bare lowercase
	// ULID; newer go-x modules would add a prefix.
	ids := ulid.NewGenerator(ulid.WithClock(cfg.Now))
	newID := func() string { return strings.ToLower(ids.New().String()) }
	if s.sessions, err = session.NewManager(sqlstore.Sessions(cfg.DB.DB), session.WithHasher(cfg.Keyring.Hasher(secrets.PurposeSession)),
		session.WithClock(cfg.Now), session.WithIDFunc(newID)); err != nil {
		return nil, fmt.Errorf("signin: sessions: %w", err)
	}
	if s.tokens, err = token.NewManager[webapi.TokenScope](TokenFormat, tokenStore{sqlstore.Tokens[webapi.TokenScope](cfg.DB.DB), cfg.DB},
		token.WithHasher(cfg.Keyring.Hasher(secrets.PurposeToken)), token.WithClock(cfg.Now), token.WithIDFunc(newID)); err != nil {
		return nil, fmt.Errorf("signin: tokens: %w", err)
	}
	s.backoff = ratelimit.NewBackoff(sqlstore.Backoff(cfg.DB.DB), ratelimit.WithClock(cfg.Now))
	if s.recovery, err = recoveryKey(ctx, cfg.DB, cfg.Keyring); err != nil {
		return nil, err
	}
	if err := s.Reload(ctx); err != nil {
		return nil, err
	}
	return s, nil
}

// cookie is the session cookie.
func (s *Service) cookie() session.Cookie {
	u, _ := url.Parse(s.cfg.PublicURL)
	return session.Cookie{Name: "wisp_session", Secure: u != nil && u.Scheme == "https"}
}

// Reload rebuilds the sign-in API (after the sign-in settings changed) and
// the account grants; sessions and tokens carry on.
func (s *Service) Reload(ctx context.Context) error {
	if err := s.rbac.Reload(ctx); err != nil {
		return fmt.Errorf("signin: grants: %w", err)
	}
	opts := []webapi.Option{
		webapi.WithPrefix(s.cfg.Prefix),
		webapi.WithCookie(s.cookie()),
		webapi.WithIssuer("Wisp"),
		webapi.WithSealer(s.cfg.Keyring.Sealer(secrets.PurposeTOTP)),
		webapi.WithClientIP(clientIP),
		webapi.WithThrottle(s.backoff),
		webapi.WithClock(s.cfg.Now),
		webapi.WithLogger(s.cfg.Log),
		webapi.WithSSOPaths("/", "/sign-in"),
		webapi.WithLoopbackAlias(s.cfg.Dev),
	}
	if s.cfg.Audit != nil {
		opts = append(opts, webapi.WithRecorder(s.cfg.Audit))
	}
	// A broken SSO configuration leaves SSO off; passwords keep working.
	problem := ""
	if s.cfg.SSO != nil {
		sso, err := s.cfg.SSO(ctx)
		var more []webapi.Option
		if err == nil {
			more, err = s.ssoOptions(sso, s.lookup)
		}
		if err != nil {
			problem = err.Error()
			s.cfg.Log.Warn("signin: SSO is off", "err", err)
		} else {
			opts = append(opts, more...)
		}
	}
	s.ssoErr.Store(&problem)
	api, err := webapi.New(webapi.Config{PublicURL: s.cfg.PublicURL, Users: s.Accounts, Sessions: s.sessions, RBAC: s.rbac,
		Domain: accounts.Domain, RecoveryKey: s.recovery, Hasher: s.Hasher, Tokens: s.tokens}, opts...)
	if err != nil {
		return fmt.Errorf("signin: %w", err)
	}
	s.api.Store(api)
	return nil
}

// clientIP is the client's address for throttling, sessions and audit: the
// one httpmw.Resolver found (behind trusted proxies, see wisp serve), else
// the TCP peer. It never reads a forwarding header itself.
func clientIP(r *http.Request) netip.Addr {
	if ip := httpmw.ClientIPFrom(r.Context()); ip.IsValid() {
		return ip
	}
	ap, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return netip.Addr{}
	}
	return ap.Addr().Unmap()
}

// SSOProblem is why the stored SSO configuration is not in use, or "".
func (s *Service) SSOProblem() string {
	if p := s.ssoErr.Load(); p != nil {
		return *p
	}
	return ""
}

func (s *Service) lookup(name string) string {
	if s.cfg.Lookup == nil {
		return ""
	}
	return s.cfg.Lookup(name)
}

// Grants reloads the account grants, after an account was added or removed.
func (s *Service) Grants(ctx context.Context) error { return s.rbac.Reload(ctx) }

// Handler serves the sign-in endpoints; mount it at Prefix+"/".
func (s *Service) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { s.api.Load().Handler().ServeHTTP(w, r) })
}

// Guard authenticates a request to the console's API with a session cookie
// or, when it has an Authorization header, an API token, and refuses it
// unless the principal holds the permission perm returns for it.
func (s *Service) Guard(perm func(*http.Request) rbac.Permission) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			api := s.api.Load()
			chain := api.Browser()
			if r.Header.Get("Authorization") != "" {
				chain = api.Bearer()
			}
			chain(api.RequirePermission(perm(r))(next)).ServeHTTP(w, r)
		})
	}
}

// TokensOnly is Guard for routes only API clients call (Terralink): a request
// without a token is refused.
func (s *Service) TokensOnly(perm func(*http.Request) rbac.Permission) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			api := s.api.Load()
			api.Bearer()(api.RequirePermission(perm(r))(next)).ServeHTTP(w, r)
		})
	}
}

// RequireRecent is the step-up guard for sensitive routes: a recent sign-in,
// and with mfa a recent second factor too when the caller's account has one
// (an account without one could otherwise never pass).
func (s *Service) RequireRecent(mfa bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			s.api.Load().RequireRecent(mfa && s.hasSecondFactor(r.Context()))(next).ServeHTTP(w, r)
		})
	}
}

// hasSecondFactor reports whether the signed-in account has TOTP on; when it
// cannot tell, it says yes, so the stricter guard applies.
func (s *Service) hasSecondFactor(ctx context.Context) bool {
	p, ok := webapi.PrincipalFrom(ctx)
	if !ok {
		return true
	}
	u, err := s.Accounts.UserByID(ctx, p.UserID)
	return err != nil || u.TOTPEnabled
}

// AreaPermission is the permission a request to the console's API needs:
// <area>:read for GET and HEAD, <area>:write for the rest, the area being
// the first path segment after prefix.
func AreaPermission(prefix string) func(*http.Request) rbac.Permission {
	return func(r *http.Request) rbac.Permission {
		rest := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, prefix), "/")
		area, _, _ := strings.Cut(rest, "/")
		if area == "" {
			area = "api"
		}
		action := "write"
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			action = "read"
		}
		return rbac.Permission{Object: area, Action: action}
	}
}

// Actor names who is calling, for the changes it makes: the account's
// username, and the token when it came with one.
func Actor(ctx context.Context) string {
	p, ok := webapi.PrincipalFrom(ctx)
	if !ok {
		return ""
	}
	if p.FromToken() {
		return p.Username + " (token)"
	}
	return p.Username
}

// Purge deletes expired sessions, tokens, SSO flows and backoff states every
// interval until ctx ends.
func (s *Service) Purge(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if _, err := sqlstore.Purge(ctx, s.cfg.DB.DB, s.cfg.Now(), sqlstore.PurgeOptions{}); err != nil && ctx.Err() == nil {
				s.cfg.Log.Warn("signin: purge", "err", err)
			}
		}
	}
}

// FollowAccounts reloads the grants whenever the accounts table changes,
// checking every interval until ctx ends: wisp account add (another process)
// writes to the database directly, and the account must work without a
// restart. Changes made through the API reload the grants at once.
func (s *Service) FollowAccounts(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	// No version yet: the first tick reloads, catching accounts added after
	// New loaded the grants but before this started.
	last := ""
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			v, err := s.accountsVersion(ctx)
			if err != nil || v == last {
				continue
			}
			if err := s.Grants(ctx); err != nil {
				if ctx.Err() == nil {
					s.cfg.Log.Warn("signin: reload grants", "err", err)
				}
				continue
			}
			last = v
		}
	}
}

// accountsVersion sums up the accounts table: it changes when an account is
// added, removed or changed.
func (s *Service) accountsVersion(ctx context.Context) (string, error) {
	var v string
	err := s.cfg.DB.Read().QueryRowContext(ctx,
		`SELECT count(*) || '/' || coalesce(max(updated_at), '') || '/' || coalesce(group_concat(id || role), '') FROM accounts`).Scan(&v)
	return v, err
}

// IssueToken issues an API token for an account (the command line's way to
// get one, for Terraform or a script): permissions nil means all the owner
// holds, ttl 0 the default. The raw token is returned once.
func (s *Service) IssueToken(ctx context.Context, accountID, name string, perms []rbac.Permission, ttl time.Duration) (string, error) {
	if perms == nil {
		perms = s.rbac.Permissions(accountID, accounts.Domain)
	}
	in := token.IssueInput[webapi.TokenScope]{Name: name, OwnerID: accountID, Scope: webapi.TokenScope{Permissions: perms}}
	if ttl > 0 {
		in.TTL = ttl
	}
	raw, _, err := s.tokens.Issue(ctx, in)
	if err != nil {
		return "", fmt.Errorf("signin: token: %w", err)
	}
	return raw, nil
}

// SetPassword replaces an account's password hash (an administrator's reset)
// and ends its sessions, but the one with id except, in one transaction. With
// tokens it revokes the account's API tokens in it too, and returns how many;
// else they stay.
func (s *Service) SetPassword(ctx context.Context, accountID, hash, except string, tokens bool) (revoked int64, err error) {
	then := []func(*store.Tx) error{s.endSessions(ctx, accountID, except)}
	if tokens {
		then = append(then, s.revokeTokens(ctx, accountID, &revoked))
	}
	if err := s.Accounts.SetPasswordHash(ctx, accountID, hash, then...); err != nil {
		return 0, err
	}
	return revoked, nil
}

// ResetSecondFactor turns an account's second factor off and ends its
// sessions, but the one with id except, in one transaction. Its API tokens
// stay.
func (s *Service) ResetSecondFactor(ctx context.Context, accountID, except string) error {
	return s.Accounts.ResetTOTP(ctx, accountID, s.endSessions(ctx, accountID, except))
}

// Unlink removes an SSO identity from an account and ends its sessions, as
// ResetSecondFactor does.
func (s *Service) Unlink(ctx context.Context, accountID, issuer, subject, except string) error {
	return s.Accounts.Unlink(ctx, accountID, issuer, subject, s.endSessions(ctx, accountID, except))
}

// DeleteAccount deletes an account, ends its sessions and revokes its API
// tokens, in one transaction.
func (s *Service) DeleteAccount(ctx context.Context, accountID string) error {
	var revoked int64
	return s.Accounts.Delete(ctx, accountID, s.endSessions(ctx, accountID, ""), s.revokeTokens(ctx, accountID, &revoked))
}

func (s *Service) revokeTokens(ctx context.Context, accountID string, revoked *int64) func(*store.Tx) error {
	return func(tx *store.Tx) (err error) {
		*revoked, err = s.tokens.RevokeOwnerTx(ctx, tx, accountID)
		return err
	}
}

func (s *Service) endSessions(ctx context.Context, accountID, except string) func(*store.Tx) error {
	return func(tx *store.Tx) error {
		_, err := s.sessions.RevokeUserTx(ctx, tx, accountID, except, "admin")
		return err
	}
}

// RevokeTokens revokes every API token of an account.
func (s *Service) RevokeTokens(ctx context.Context, accountID string) error {
	_, err := s.tokens.RevokeOwner(ctx, accountID)
	return err
}

const recoveryMeta = "auth.recovery_key"

// recoveryKey returns the key of the recovery codes' digests: 32 random
// bytes made once and kept in meta, sealed with the keyring.
func recoveryKey(ctx context.Context, db *store.DB, kr *keyring.Keyring) ([]byte, error) {
	aad := []byte("meta/" + recoveryMeta)
	var v string
	err := db.Read().QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, recoveryMeta).Scan(&v)
	if err == nil {
		sealed, err := base64.StdEncoding.DecodeString(v)
		if err != nil {
			return nil, fmt.Errorf("signin: recovery key: %w", err)
		}
		key, err := kr.Open(secrets.PurposeAuth, aad, sealed)
		if err != nil {
			return nil, fmt.Errorf("signin: recovery key: %w", err)
		}
		return key, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("signin: recovery key: %w", err)
	}
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	sealed, err := kr.Seal(secrets.PurposeAuth, aad, key)
	if err != nil {
		return nil, fmt.Errorf("signin: recovery key: %w", err)
	}
	// Two processes racing keep the first key.
	if _, err := db.Write().ExecContext(ctx, `INSERT INTO meta (key, value, updated_at) VALUES (?, ?, ?) ON CONFLICT (key) DO NOTHING`,
		recoveryMeta, base64.StdEncoding.EncodeToString(sealed), time.Now().UnixMicro()); err != nil {
		return nil, fmt.Errorf("signin: recovery key: %w", err)
	}
	return recoveryKey(ctx, db, kr)
}
