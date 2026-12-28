package signin

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/session"
	"github.com/aurimasniekis/go-x/auth/token"
	"github.com/aurimasniekis/go-x/auth/webapi"

	"github.com/aurimasniekis/go-wisp/internal/store"
)

// linked makes sam with a second factor, a linked identity, a session and an
// API token, beside ada.
func linked(t *testing.T) (s *Service, id string, b *ssoBrowser) {
	t.Helper()
	ctx := t.Context()
	s = newService(t, &SSO{}, nil)
	newAccount(t, s, "ada")
	id = newAccount(t, s, "sam")
	b = signIn(t, s, "sam")
	if err := s.Accounts.LinkIdentity(ctx, id, "https://idp.example", "abc"); err != nil {
		t.Fatal(err)
	}
	if err := s.Accounts.BeginTOTP(ctx, id, []byte("secret")); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.Accounts.EnableTOTP(ctx, id, []byte("secret"), 1, [][]byte{[]byte("digest")}); err != nil || !ok {
		t.Fatalf("enable: %v %v", ok, err)
	}
	if _, err := s.IssueToken(ctx, id, "phone", nil, time.Hour); err != nil {
		t.Fatal(err)
	}
	return s, id, b
}

// state is what is stored of an account.
type state struct {
	exists, twoFactor                 bool
	hash                              string
	identities, codes, sessions, toks int
}

func stateOf(t *testing.T, s *Service, id string) state {
	t.Helper()
	var st state
	err := s.cfg.DB.Read().QueryRowContext(t.Context(), `SELECT
		EXISTS (SELECT 1 FROM accounts WHERE id = ?1), COALESCE((SELECT totp_enabled FROM accounts WHERE id = ?1), 0),
		COALESCE((SELECT password_hash FROM accounts WHERE id = ?1), ''),
		(SELECT count(*) FROM account_identities WHERE account_id = ?1), (SELECT count(*) FROM account_recovery_codes WHERE account_id = ?1),
		(SELECT count(*) FROM auth_sessions WHERE user_id = ?1 AND revoked_at = 0), (SELECT count(*) FROM auth_api_tokens WHERE owner_id = ?1 AND revoked_at = 0)`, id).
		Scan(&st.exists, &st.twoFactor, &st.hash, &st.identities, &st.codes, &st.sessions, &st.toks)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// TestAccountChangesAreWhole: an administrator's change and the end of the
// account's sessions and tokens are stored together or not at all.
func TestAccountChangesAreWhole(t *testing.T) {
	t.Parallel()
	const failing = `CREATE TRIGGER broken BEFORE UPDATE OF revoked_at ON `
	for _, tt := range []struct {
		name, table string
		do          func(ctx context.Context, s *Service, id string) error
		after       func(before state) state
	}{
		{"password", "auth_sessions", func(ctx context.Context, s *Service, id string) error {
			_, err := s.SetPassword(ctx, id, "new", "", false)
			return err
		}, func(st state) state { st.hash, st.sessions = "new", 0; return st }},
		{"password and tokens", "auth_api_tokens", func(ctx context.Context, s *Service, id string) error {
			n, err := s.SetPassword(ctx, id, "new", "", true)
			if err == nil && n != 1 {
				return fmt.Errorf("%d tokens revoked, want 1", n)
			}
			return err
		},
			func(st state) state { st.hash, st.sessions, st.toks = "new", 0, 0; return st }},
		{"second factor", "auth_sessions", func(ctx context.Context, s *Service, id string) error { return s.ResetSecondFactor(ctx, id, "") },
			func(st state) state { st.twoFactor, st.codes, st.sessions = false, 0, 0; return st }},
		{"unlink", "auth_sessions", func(ctx context.Context, s *Service, id string) error {
			return s.Unlink(ctx, id, "https://idp.example", "abc", "")
		}, func(st state) state { st.identities, st.sessions = 0, 0; return st }},
		{"delete", "auth_api_tokens", func(ctx context.Context, s *Service, id string) error { return s.DeleteAccount(ctx, id) },
			func(state) state { return state{} }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s, id, _ := linked(t)
			before := stateOf(t, s, id)
			if before.sessions != 1 || before.toks != 1 || before.codes != 1 || before.identities != 1 {
				t.Fatalf("before: %+v", before)
			}
			exec := func(q string) {
				t.Helper()
				if _, err := s.cfg.DB.Write().ExecContext(t.Context(), q); err != nil {
					t.Fatal(err)
				}
			}
			exec(failing + tt.table + ` BEGIN SELECT RAISE(ABORT, 'broken'); END`)
			if err := tt.do(t.Context(), s, id); err == nil {
				t.Fatal("no error")
			}
			if got := stateOf(t, s, id); got != before {
				t.Errorf("after a failure: %+v, want %+v", got, before)
			}
			exec(`DROP TRIGGER broken`)
			if err := tt.do(t.Context(), s, id); err != nil {
				t.Fatal(err)
			}
			if got, want := stateOf(t, s, id), tt.after(before); got != want {
				t.Errorf("after: %+v, want %+v", got, want)
			}
		})
	}
}

// TestWritesNeedTheSession: a write that carries a session's check is refused
// in its transaction once the session has ended, and stores nothing.
func TestWritesNeedTheSession(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		do   func(ctx context.Context, s *Service, id, tok string) error
	}{
		{"password", func(ctx context.Context, s *Service, id, _ string) error {
			u, err := s.Accounts.UserByID(ctx, id)
			if err != nil {
				return err
			}
			_, err = s.Accounts.ReplacePasswordHash(ctx, id, u.PasswordHash, "new")
			return err
		}},
		{"begin the second factor", func(ctx context.Context, s *Service, id, _ string) error {
			return s.Accounts.BeginTOTP(ctx, id, []byte("other"))
		}},
		{"disable the second factor", func(ctx context.Context, s *Service, id, _ string) error { return s.Accounts.DisableTOTP(ctx, id) }},
		{"recovery codes", func(ctx context.Context, s *Service, id, _ string) error {
			return s.Accounts.ReplaceRecoveryCodes(ctx, id, [][]byte{[]byte("a"), []byte("b")})
		}},
		{"link", func(ctx context.Context, s *Service, id, _ string) error {
			return s.Accounts.LinkIdentity(ctx, id, "https://idp.example", "def")
		}},
		{"unlink", func(ctx context.Context, s *Service, id, _ string) error {
			return s.Accounts.UnlinkIdentity(ctx, id, "https://idp.example", "abc")
		}},
		{"issue a token", func(ctx context.Context, s *Service, id, _ string) error {
			_, err := s.IssueToken(ctx, id, "another", nil, time.Hour)
			return err
		}},
		{"revoke a token", func(ctx context.Context, s *Service, _, tok string) error { return s.tokens.Revoke(ctx, tok) }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s, id, b := linked(t)
			cookie, ok := s.cookie().Value(withSession(t, s, b))
			if !ok {
				t.Fatal("no session")
			}
			toks, err := s.tokens.List(t.Context(), token.Filter{OwnerID: id})
			if err != nil || len(toks) != 1 {
				t.Fatalf("tokens: %v %v", toks, err)
			}
			ctx := webapi.ContextWithChangeCheck(t.Context(), func(ctx context.Context, q session.Querier, now webapi.User) error {
				if _, ok := q.(*store.Tx); !ok || now.ID != id {
					t.Errorf("checked with %T for %q", q, now.ID)
				}
				if _, err := s.sessions.ValidateTx(ctx, q, cookie); err != nil {
					return webapi.ErrAccountChanged
				}
				return nil
			})
			if err := s.sessions.Revoke(t.Context(), cookie, ""); err != nil {
				t.Fatal(err)
			}
			before := stateOf(t, s, id)
			if err := tt.do(ctx, s, id, toks[0].ID); !errors.Is(err, webapi.ErrAccountChanged) {
				t.Errorf("error %v, want ErrAccountChanged", err)
			}
			if got := stateOf(t, s, id); got != before {
				t.Errorf("after: %+v, want %+v", got, before)
			}
		})
	}
}
