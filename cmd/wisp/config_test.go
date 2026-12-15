package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/setup"
)

func TestConfigCmd(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "wisp.db")
	conn, err := openDB(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	d := setup.Default()
	d.Operators = []persona.Operator{{ID: "me", Name: "Sam Example"}}
	if _, err := setup.Seed(ctx, setup.NewStores(conn), d, "test"); err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	// flag stops at the first argument: --db goes before them.
	cfgf := func(stdin string, cmd string, rest ...string) (string, error) {
		var out bytes.Buffer
		err := run(ctx, append([]string{"config", cmd, "--db", path}, rest...), strings.NewReader(stdin), &out)
		return out.String(), err
	}
	if out, err := cfgf(`{"type":"http","url":"https://notes.example.com/mcp","headers":{"Authorization":"Bearer ${NOTES_TOKEN}"}}`, "put", "mcp_server", "notes"); err != nil || !strings.Contains(out, "revision 1") {
		t.Fatalf("put: %q, %v", out, err)
	}
	if out, err := cfgf("", "get", "mcp_server", "notes"); err != nil || !strings.Contains(out, `"url": "https://notes.example.com/mcp"`) {
		t.Fatalf("get: %q, %v", out, err)
	}
	if out, err := cfgf("", "list", "mcp_server"); err != nil || !strings.Contains(out, "notes") || !strings.Contains(out, "cli") {
		t.Fatalf("list: %q, %v", out, err)
	}
	// The setup's checks apply: the brain can't name a server that doesn't exist.
	brain, err := cfgf("", "get", "settings", "brain")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cfgf(strings.Replace(brain, `"model"`, `"mcp": ["nope"], "model"`, 1), "put", "settings", "brain"); err == nil {
		t.Error("brain with an unknown MCP server: no error")
	}
	if out, err := cfgf("", "delete", "mcp_server", "notes"); err != nil || !strings.Contains(out, "deleted") {
		t.Fatalf("delete: %q, %v", out, err)
	}
	if _, err := cfgf("", "get", "mcp_server", "notes"); err == nil {
		t.Error("get after delete: no error")
	}
	if _, err := cfgf("", "get", "nokind", "x"); err == nil {
		t.Error("unknown kind: no error")
	}
}
