package conversation_test

import (
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/conversation"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/migrations"
)

func TestPrune(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, store.Options{Path: filepath.Join(t.TempDir(), "wisp.db"), Migrations: migrations.Main(), Extra: migrations.Go()})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Write().ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	conv := func(id string, ended *time.Time) {
		var e any
		if ended != nil {
			e = ended.UnixMicro()
		}
		exec(`INSERT INTO conversations (id, operator, origin, started_at, last_at, ended_at) VALUES (?, 'me', 'operator', ?, ?, ?)`,
			id, now.Add(-100*24*time.Hour).UnixMicro(), now.UnixMicro(), e)
	}
	item := func(id, convID, thread string) {
		exec(`INSERT INTO items (id, ts, trace, actor, type, thread, conversation) VALUES (?, ?, 'me', '{}', 'brain.turn', ?, ?)`,
			id, now.UnixMicro(), thread, convID)
	}
	old, recent := now.Add(-40*24*time.Hour), now.Add(-time.Hour)
	conv("old", &old)        // pruned; its thread th-a has no item left
	conv("old-shared", &old) // pruned; th-b still has an item in "recent"
	conv("old-fb", &old)     // kept: it has feedback
	conv("recent", &recent)  // kept: too new
	conv("open", nil)        // kept: not ended
	item("i1", "old", "th-a")
	item("i2", "old", "")
	item("i3", "old-shared", "th-b")
	item("i4", "recent", "th-b")
	item("i5", "old-fb", "th-c")
	exec(`INSERT INTO feedback (id, conversation_id, author, created_at, updated_at) VALUES ('f1', 'old-fb', 'me', 1, 1)`)

	p, err := conversation.Prune(ctx, db, now.Add(-30*24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if p.Conversations != 2 || p.Items != 3 || !slices.Equal(p.Threads, []string{"th-a"}) || p.Full() {
		t.Fatalf("pruned %+v", p)
	}
	var left []string
	rows, err := db.Read().QueryContext(ctx, `SELECT id FROM conversations ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		_ = rows.Scan(&id)
		left = append(left, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(left, []string{"old-fb", "open", "recent"}) {
		t.Errorf("left %q", left)
	}
	if p, _ = conversation.Prune(ctx, db, now.Add(-30*24*time.Hour)); p.Conversations != 0 {
		t.Errorf("pruned again: %+v", p)
	}
}
