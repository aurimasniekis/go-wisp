package migrations_test

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/migrations"
)

func TestMCPFor(t *testing.T) {
	ctx := t.Context()
	all := migrations.Go()
	var mcpFor func() error
	db, err := store.Open(ctx, store.Options{Path: filepath.Join(t.TempDir(), "wisp.db"), Migrations: migrations.Main(), Extra: all})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	put := func(kind, id, doc string) {
		if _, err := db.Write().ExecContext(ctx, `INSERT INTO resources (kind, id, position, doc, revision, created_at, updated_at, updated_by)
			VALUES (?, ?, 0, ?, 1, 0, 0, 'setup')`, kind, id, doc); err != nil {
			t.Fatal(err)
		}
	}
	put("settings", "brain", `{"model":"sonnet","mcp":["notes","music","gone"]}`)
	put("mcp_server", "notes", `{"type":"http","url":"https://notes.example.com/mcp"}`)
	put("mcp_server", "music", `{"type":"http","url":"https://music.example.com/mcp","for":["workers"]}`)
	put("mcp_server", "other", `{"type":"http","url":"https://other.example.com/mcp"}`)
	for _, m := range all {
		if m.Name == "mcp_for" {
			mcpFor = func() error {
				tx, err := db.Write().BeginTx(ctx, nil)
				if err != nil {
					return err
				}
				if err := m.Func(ctx, tx); err != nil {
					_ = tx.Rollback()
					return err
				}
				return tx.Commit()
			}
		}
	}
	if mcpFor == nil {
		t.Fatal("no mcp_for migration")
	}
	for range 2 { // running it again changes nothing
		if err := mcpFor(); err != nil {
			t.Fatal(err)
		}
	}
	get := func(kind, id string) map[string]any {
		var raw string
		if err := db.Read().QueryRowContext(ctx, `SELECT doc FROM resources WHERE kind = ? AND id = ?`, kind, id).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(raw), &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	if b := get("settings", "brain"); b["mcp"] != nil || b["model"] != "sonnet" {
		t.Errorf("brain settings: %v", b)
	}
	for id, want := range map[string]any{"notes": []any{"brain"}, "music": []any{"workers", "brain"}, "other": nil} {
		if got := get("mcp_server", id)["for"]; !reflect.DeepEqual(got, want) {
			t.Errorf("%s for = %v, want %v", id, got, want)
		}
	}
}
