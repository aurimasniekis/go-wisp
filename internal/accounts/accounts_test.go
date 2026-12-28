package accounts_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/auth/oidc"
	"github.com/aurimasniekis/go-x/auth/webapi"
	"github.com/aurimasniekis/go-x/auth/webapi/webapitest"

	"github.com/aurimasniekis/go-wisp/internal/accounts"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/migrations"
)

func open(t *testing.T) *store.DB {
	t.Helper()
	db, err := store.Open(t.Context(), store.Options{Path: filepath.Join(t.TempDir(), "wisp.db"), Migrations: migrations.Main(), Extra: migrations.Go()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// seeder adds users with every field, as the conformance suite needs.
type seeder struct {
	*accounts.Store
	db *store.DB
	t  *testing.T
}

func (s seeder) Add(u webapi.User) {
	_, err := s.db.Write().ExecContext(context.Background(), `INSERT INTO accounts (id, username, display_name, password_hash, totp_secret, totp_enabled, totp_last_step, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, 0, 0)`, u.ID, u.Username, u.DisplayName, u.PasswordHash, u.TOTPSecret, u.TOTPEnabled, u.TOTPLastStep)
	if err != nil {
		s.t.Fatal(err)
	}
}

func TestConformance(t *testing.T) {
	webapitest.Run(t, func(t *testing.T) webapitest.Seeder {
		db := open(t)
		return seeder{Store: accounts.New(db), db: db, t: t}
	})
}

func TestIdentityConformance(t *testing.T) {
	webapitest.RunIdentities(t, func(t *testing.T) webapitest.IdentitySeeder {
		db := open(t)
		return seeder{Store: accounts.New(db), db: db, t: t}
	})
}

func TestChangeCheckConformance(t *testing.T) {
	webapitest.RunChangeCheck(t, func(t *testing.T) webapitest.Seeder {
		db := open(t)
		return seeder{Store: accounts.New(db), db: db, t: t}
	})
}

func TestAdmin(t *testing.T) {
	ctx := t.Context()
	s := accounts.New(open(t))
	if _, err := s.Create(ctx, "Bad Name", "", ""); apperr.CodeOf(err) != apperr.CodeInvalid {
		t.Errorf("a bad username: %v", err)
	}
	a, err := s.Create(ctx, " Sam ", "Sam R", "$argon2id$x")
	if err != nil || a.Username != "sam" || !a.HasPassword || a.Role != "admin" {
		t.Fatalf("create: %+v %v", a, err)
	}
	if _, err := s.Create(ctx, "sam", "", ""); apperr.CodeOf(err) != apperr.CodeConflict {
		t.Errorf("a second sam: %v", err)
	}
	if err := s.Delete(ctx, a.ID); apperr.CodeOf(err) != apperr.CodeConflict {
		t.Errorf("deleting the last account: %v", err)
	}
	grants, err := s.LoadGrants(ctx)
	if err != nil || len(grants) != 1 || grants[0].Subject != a.ID || grants[0].Role != accounts.RoleAdmin || grants[0].Domain != accounts.Domain {
		t.Errorf("grants: %+v %v", grants, err)
	}

	// A first SSO sign-in makes an account named after the identity; a second one finds it.
	c := oidc.Claims{Issuer: "https://idp.example", Subject: "abc", Email: "Sam@example.com", Name: "Sam SSO"}
	u, err := s.CreateFederated(ctx, c)
	if err != nil || u.Username != "sam-2" {
		t.Fatalf("federated: %+v %v", u, err)
	}
	if fa, _ := s.Get(ctx, u.ID); fa.Role != "operator" || len(fa.Operators) != 0 {
		t.Errorf("an SSO account starts as an operator account with no operators: %+v", fa)
	}
	if acc, _ := s.AccessOf(ctx, u.ID); acc.All || acc.Sees("me") {
		t.Errorf("its access: %+v", acc)
	}
	if err := s.SetAccess(ctx, u.ID, "operator", []string{"me", "me", " "}); err != nil {
		t.Fatal(err)
	}
	if acc, _ := s.AccessOf(ctx, u.ID); !acc.Sees("me") || len(acc.Operators) != 1 {
		t.Errorf("linked: %+v", acc)
	}
	if err := s.SetAccess(ctx, u.ID, "root", nil); apperr.CodeOf(err) != apperr.CodeInvalid {
		t.Errorf("an unknown role: %v", err)
	}
	again, err := s.CreateFederated(ctx, c)
	if err != nil || again.ID != u.ID {
		t.Errorf("the same identity again: %+v %v", again, err)
	}
	if err := s.Unlink(ctx, u.ID, c.Issuer, c.Subject); apperr.CodeOf(err) != apperr.CodeConflict {
		t.Errorf("unlinking an SSO-only account's identity: %v", err)
	}
	if ids, _ := s.AccountIdentities(ctx, u.ID); len(ids) != 1 || ids[0].Email != "Sam@example.com" {
		t.Errorf("identities: %+v", ids)
	}
	if err := s.Delete(ctx, u.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UserByIdentity(ctx, c.Issuer, c.Subject); err == nil {
		t.Error("a deleted account's identity still signs in")
	}
}
