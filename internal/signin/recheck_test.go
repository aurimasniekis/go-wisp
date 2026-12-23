package signin

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/rbac"
	"github.com/aurimasniekis/go-x/auth/token"
)

// TestRecheckWritesNothing: an open stream's check of a token neither waits
// for the database's write lock nor records the token's use.
func TestRecheckWritesNothing(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := newService(t, &SSO{}, nil)
	acc, err := s.Accounts.Create(ctx, "sam", "Sam", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Grants(ctx); err != nil {
		t.Fatal(err)
	}
	raw, err := s.IssueToken(ctx, acc.ID, "phone", nil, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := s.cfg.DB.Write().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()

	checking, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	r, err := http.NewRequestWithContext(checking, http.MethodGet, "https://wisp.example.com/", nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Authorization", "Bearer "+raw)
	got, err := s.Recheck(r, rbac.Permission{Object: "app", Action: "read"})
	if err != nil || got != acc.ID {
		t.Fatalf("recheck under a write lock: %q %v", got, err)
	}
	recs, err := s.tokens.List(ctx, token.Filter{OwnerID: acc.ID})
	if err != nil || len(recs) != 1 {
		t.Fatalf("tokens: %v %v", recs, err)
	}
	if !recs[0].LastUsedAt.IsZero() {
		t.Errorf("last use recorded: %v", recs[0].LastUsedAt)
	}
}
