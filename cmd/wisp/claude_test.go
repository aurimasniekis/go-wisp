package main

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/claude/headless"
	"github.com/aurimasniekis/go-x/claude/headless/headlesstest"

	"github.com/aurimasniekis/go-wisp/internal/api"
	"github.com/aurimasniekis/go-wisp/internal/memory"
	"github.com/aurimasniekis/go-wisp/internal/secrets"
	"github.com/aurimasniekis/go-wisp/internal/store/storetest"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

func TestMain(m *testing.M) {
	headlesstest.Main()
	os.Exit(m.Run())
}

// TestHostClaude: what serve sets up to run claude, the stock-line writer
// and the memory dreams, gets the stored credential in its environment only.
func TestHostClaude(t *testing.T) {
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "env-token")
	t.Setenv("ANTHROPIC_API_KEY", "env-key")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "env-bearer")
	ctx := t.Context()
	conn, err := openDB(ctx, storetest.Path(t))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	// Something to dream about.
	at := time.Now().Add(-time.Hour)
	if _, err := conn.Write().ExecContext(ctx, `INSERT INTO conversations (id, operator, origin, started_at, last_at, playground)
		VALUES ('c1', 'me', 'operator', 0, 0, 0)`); err != nil {
		t.Fatal(err)
	}
	if err := trace.Insert(ctx, conn, trace.Item{ID: trace.NewID(at), TS: at, Trace: "me", Conversation: "c1", Type: "operator.message",
		Data: map[string]any{"text": "My sister Ona's birthday is on 3 May."}, Actor: trace.Actor{Kind: trace.ActorOperator}}); err != nil {
		t.Fatal(err)
	}
	lookup := func(name string) string {
		if name == "CLAUDE_CODE_OAUTH_TOKEN" {
			return "oauth-secret"
		}
		return ""
	}
	for _, tc := range []struct {
		name string
		run  func(t *testing.T, d *api.Deps)
	}{
		{name: "stock lines", run: func(t *testing.T, d *api.Deps) {
			if _, _, err := d.LineWriter(t.Context(), "write lines"); err == nil {
				t.Fatal("want the fake's failure")
			}
		}},
		{name: "dream", run: func(t *testing.T, d *api.Deps) {
			if _, err := d.Memory.Dream(t.Context(), "me", memory.Settings{Enabled: true}); err == nil {
				t.Fatal("want the fake's failure")
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake, err := headlesstest.New(headlesstest.Script{headlesstest.Exit(1)})
			if err != nil {
				t.Fatal(err)
			}
			defer fake.Close()
			d := &api.Deps{}
			if err := hostClaude(d, conn, lookup, nil, slog.New(slog.DiscardHandler), headless.WithBinary(fake.Path())); err != nil {
				t.Fatal(err)
			}
			tc.run(t, d)
			calls, err := fake.Calls()
			if err != nil || len(calls) == 0 {
				t.Fatalf("calls %d: %v", len(calls), err)
			}
			call := calls[len(calls)-1]
			for name, want := range map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": "oauth-secret", "ANTHROPIC_API_KEY": "", "ANTHROPIC_AUTH_TOKEN": ""} {
				if got, _ := call.Getenv(name); got != want {
					t.Errorf("%s = %q, want %q", name, got, want)
				}
			}
			if strings.Contains(strings.Join(call.Args, " "), "oauth-secret") {
				t.Error("the token is on the command line")
			}
		})
	}
}

// TestSecretLookup: without a key-encryption key the secrets folder is read;
// with one, a stored secret that does not open is reported.
func TestSecretLookup(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	storetest.Seed(t, filepath.Join(dir, "wisp.db"))
	db := filepath.Join(dir, "wisp.db")
	conn, err := openDB(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if err := os.WriteFile(filepath.Join(dir, "CLAUDE_CODE_OAUTH_TOKEN"), []byte("from-file"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(EnvSecretsDir, dir)
	t.Setenv(secrets.EnvKEKFile, "")
	t.Setenv(secrets.EnvKEK, "")

	lookup, check, err := secretLookup(ctx, conn, db, io.Discard)
	if err != nil || check != nil {
		t.Fatalf("without a key: %v, check %v", err, check != nil)
	}
	if got := lookup("CLAUDE_CODE_OAUTH_TOKEN"); got != "from-file" {
		t.Errorf("without a key: %q", got)
	}

	t.Setenv(secrets.EnvKEK, base64.StdEncoding.EncodeToString([]byte(strings.Repeat("k", 32))))
	lookup, check, err = secretLookup(ctx, conn, db, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if err := check("ANTHROPIC_API_KEY"); err != nil {
		t.Errorf("a secret that is not stored: %v", err)
	}
	if _, err := conn.Write().ExecContext(ctx, `INSERT INTO secrets (name, value_enc, rotated_at, created_at, updated_at)
		VALUES ('ANTHROPIC_API_KEY', x'00', 0, 0, 0)`); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ANTHROPIC_API_KEY", "env-key")
	if err := check("ANTHROPIC_API_KEY"); err == nil {
		t.Error("a secret that does not open: no error")
	}
	if got := lookup("ANTHROPIC_API_KEY"); got != "" {
		t.Errorf("a secret that does not open was replaced by %q", got)
	}
	if err := check("ANTHROPIC_API_KEY"); errors.Is(err, secrets.ErrRead) {
		t.Errorf("a secret that does not open reads as not read: %v", err)
	}

	// A cancelled context is a read failure, not a broken secret.
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	err = secretCheck(cancelled, secrets.New(conn, nil, nil))("ANTHROPIC_API_KEY")
	if !errors.Is(err, secrets.ErrRead) || !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: %v", err)
	}
}
