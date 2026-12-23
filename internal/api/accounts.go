package api

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/auth/webapi"

	"github.com/aurimasniekis/go-wisp/internal/accounts"
)

// MinPassword is the shortest password an administrator may set.
const MinPassword = 10

var errNoAccounts = apperr.New(apperr.CodeUnavailable, "sign-in is not set up")

// stepUp is the step-up guard as an operation middleware: a recent password
// sign-in, and with mfa a recent second factor (401 reauth_required or
// mfa_required, which the console answers with POST /auth/reauth).
func (d *Deps) stepUp(mfa bool) func(huma.Context, func(huma.Context)) {
	return func(ctx huma.Context, next func(huma.Context)) {
		if d.SignIn == nil {
			next(ctx)
			return
		}
		r, w := humago.Unwrap(ctx)
		d.SignIn.RequireRecent(mfa)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { next(ctx) })).ServeHTTP(w, r)
	}
}

type AccountPath struct {
	ID string `path:"id" doc:"The account's id or username"`
}

func (d *Deps) account(ctx context.Context, idOrName string) (accounts.Account, error) {
	if d.SignIn == nil {
		return accounts.Account{}, fail(errNoAccounts)
	}
	a, err := d.SignIn.Accounts.Get(ctx, idOrName)
	return a, fail(err)
}

// hash hashes a new password an administrator sets.
func (d *Deps) hash(ctx context.Context, pw string) (string, error) {
	if len(pw) < MinPassword {
		return "", apperr.New(apperr.CodeInvalid, "a password needs at least %d characters", MinPassword)
	}
	return d.SignIn.Hasher.Hash(ctx, pw)
}

func registerAccounts(a huma.API, d *Deps) {
	tag := "Accounts"
	sensitive := func(o huma.Operation, mfa bool) huma.Operation {
		o.Middlewares = huma.Middlewares{d.stepUp(mfa)}
		return o
	}
	huma.Register(a, op("list-accounts", http.MethodGet, "/accounts", "Who may sign in to the console", tag),
		func(ctx context.Context, _ *struct{}) (*body[list[accounts.Account]], error) {
			if d.SignIn == nil {
				return nil, fail(errNoAccounts)
			}
			as, err := d.SignIn.Accounts.List(ctx)
			return &body[list[accounts.Account]]{list[accounts.Account]{Items: as}}, fail(err)
		})
	type createIn struct {
		Body struct {
			Username    string `json:"username" minLength:"1" maxLength:"63"`
			DisplayName string `json:"display_name,omitempty" maxLength:"100"`
			Password    string `json:"password,omitempty" doc:"Empty for an account that signs in through SSO only" maxLength:"1024"`
		}
	}
	huma.Register(a, sensitive(op("create-account", http.MethodPost, "/accounts",
		"Add an account (an administrator, for now); needs a recent sign-in", tag), false),
		func(ctx context.Context, in *createIn) (*body[accounts.Account], error) {
			if d.SignIn == nil {
				return nil, fail(errNoAccounts)
			}
			h := ""
			if in.Body.Password != "" {
				var err error
				if h, err = d.hash(ctx, in.Body.Password); err != nil {
					return nil, fail(err)
				}
			}
			acc, err := d.SignIn.Accounts.Create(ctx, in.Body.Username, in.Body.DisplayName, h)
			if err != nil {
				return nil, fail(err)
			}
			return &body[accounts.Account]{acc}, fail(d.SignIn.Grants(ctx))
		})
	huma.Register(a, op("get-account", http.MethodGet, "/accounts/{id}", "An account", tag),
		func(ctx context.Context, in *AccountPath) (*body[accounts.Account], error) {
			acc, err := d.account(ctx, in.ID)
			return &body[accounts.Account]{acc}, err
		})
	type renameIn struct {
		AccountPath
		Body struct {
			DisplayName string `json:"display_name" maxLength:"100"`
		}
	}
	huma.Register(a, op("rename-account", http.MethodPatch, "/accounts/{id}", "Change an account's display name", tag),
		func(ctx context.Context, in *renameIn) (*body[accounts.Account], error) {
			acc, err := d.account(ctx, in.ID)
			if err != nil {
				return nil, err
			}
			if err := d.SignIn.Accounts.Rename(ctx, acc.ID, in.Body.DisplayName); err != nil {
				return nil, fail(err)
			}
			acc, err = d.account(ctx, acc.ID)
			return &body[accounts.Account]{acc}, err
		})
	type passwordIn struct {
		AccountPath
		Body struct {
			Password string `json:"password" minLength:"1" maxLength:"1024"`
		}
	}
	huma.Register(a, sensitive(op("set-account-password", http.MethodPost, "/accounts/{id}/password",
		"Set an account's password (its sessions end); needs a recent sign-in with the second factor", tag), true),
		func(ctx context.Context, in *passwordIn) (*struct{}, error) {
			acc, err := d.account(ctx, in.ID)
			if err != nil {
				return nil, err
			}
			h, err := d.hash(ctx, in.Body.Password)
			if err != nil {
				return nil, fail(err)
			}
			if err := d.SignIn.Accounts.SetPasswordHash(ctx, acc.ID, h); err != nil {
				return nil, fail(err)
			}
			return nil, fail(d.endSessions(ctx, acc.ID))
		})
	huma.Register(a, sensitive(op("reset-account-2fa", http.MethodPost, "/accounts/{id}/reset-2fa",
		"Turn an account's second factor off, for someone who lost it (its sessions end); needs a recent sign-in with the second factor", tag), true),
		func(ctx context.Context, in *AccountPath) (*struct{}, error) {
			acc, err := d.account(ctx, in.ID)
			if err != nil {
				return nil, err
			}
			if err := d.SignIn.Accounts.DisableTOTP(ctx, acc.ID); err != nil {
				return nil, fail(err)
			}
			return nil, fail(d.endSessions(ctx, acc.ID))
		})
	type accessIn struct {
		ID   string `path:"id" doc:"The account's id or username"`
		Body struct {
			Role      string   `json:"role" enum:"admin,operator" doc:"admin: everything; operator: only the operators listed"`
			Operators []string `json:"operators" maxItems:"100" doc:"The operators the account is linked to: those an operator account sees, and those an admin speaks for"`
		}
	}
	huma.Register(a, sensitive(op("set-account-access", http.MethodPut, "/accounts/{id}/access",
		"Set an account's role and the operators it is linked to (the last admin stays one); needs a recent sign-in with the second factor", tag), true),
		func(ctx context.Context, in *accessIn) (*body[accounts.Account], error) {
			acc, err := d.account(ctx, in.ID)
			if err != nil {
				return nil, err
			}
			for _, o := range in.Body.Operators {
				if _, err := d.Config.Get(ctx, "operator", o); err != nil {
					return nil, apperr.New(apperr.CodeInvalid, "no operator %q", o)
				}
			}
			if err := d.SignIn.Accounts.SetAccess(ctx, acc.ID, in.Body.Role, in.Body.Operators); err != nil {
				return nil, fail(err)
			}
			if err := d.SignIn.Grants(ctx); err != nil {
				return nil, fail(err)
			}
			acc, err = d.account(ctx, acc.ID)
			return &body[accounts.Account]{acc}, err
		})
	huma.Register(a, sensitive(op("delete-account", http.MethodDelete, "/accounts/{id}",
		"Remove an account with its sessions and tokens (never the last one); needs a recent sign-in with the second factor", tag), true),
		func(ctx context.Context, in *AccountPath) (*struct{}, error) {
			acc, err := d.account(ctx, in.ID)
			if err != nil {
				return nil, err
			}
			if err := d.SignIn.Accounts.Delete(ctx, acc.ID); err != nil {
				return nil, fail(err)
			}
			if err := d.endSessions(ctx, acc.ID); err != nil {
				return nil, fail(err)
			}
			if err := d.SignIn.RevokeTokens(ctx, acc.ID); err != nil {
				return nil, fail(err)
			}
			return nil, fail(d.SignIn.Grants(ctx))
		})
	huma.Register(a, op("list-account-identities", http.MethodGet, "/accounts/{id}/identities", "An account's SSO identities", tag),
		func(ctx context.Context, in *AccountPath) (*body[list[accounts.Identity]], error) {
			acc, err := d.account(ctx, in.ID)
			if err != nil {
				return nil, err
			}
			ids, err := d.SignIn.Accounts.AccountIdentities(ctx, acc.ID)
			return &body[list[accounts.Identity]]{list[accounts.Identity]{Items: ids}}, fail(err)
		})
	type unlinkIn struct {
		AccountPath
		Issuer  string `query:"issuer" required:"true"`
		Subject string `query:"subject" required:"true"`
	}
	huma.Register(a, sensitive(op("unlink-account-identity", http.MethodDelete, "/accounts/{id}/identities",
		"Unlink an SSO identity from an account, not its only way to sign in (its sessions end, its API tokens stay); needs a recent sign-in", tag), false),
		func(ctx context.Context, in *unlinkIn) (*struct{}, error) {
			acc, err := d.account(ctx, in.ID)
			if err != nil {
				return nil, err
			}
			if err := d.SignIn.Accounts.Unlink(ctx, acc.ID, in.Issuer, in.Subject); err != nil {
				return nil, fail(err)
			}
			// A retry finds no identity, so a client that gave up must not
			// stop this, and the error says how else to end the sessions.
			revoke, cancel := context.WithTimeout(context.WithoutCancel(ctx), revokeTimeout)
			defer cancel()
			if d.revoking != nil {
				d.revoking(revoke)
			}
			if err := d.endSessions(revoke, acc.ID); err != nil {
				if d.Log != nil {
					d.Log.Error("api: end sessions after an unlink", "account", acc.ID, "err", err)
				}
				return nil, fail(apperr.Wrap(apperr.CodeInternal, err, "the identity is unlinked, but the account's sessions were not ended: "+
					"set a new password for the account to end them (for your own, sign out everywhere else on your account page)"))
			}
			return nil, nil
		})
}

// revokeTimeout bounds a session revocation that goes on without its request.
const revokeTimeout = 10 * time.Second

// endSessions ends an account's sessions, but the caller's own: an
// administrator changing their own password keeps this session.
func (d *Deps) endSessions(ctx context.Context, accountID string) error {
	except := ""
	if p, ok := webapi.PrincipalFrom(ctx); ok && p.UserID == accountID {
		except = p.SessionID
	}
	return d.SignIn.RevokeSessions(ctx, accountID, except)
}
