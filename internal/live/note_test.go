package live_test

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/live"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/trace"
	"github.com/aurimasniekis/go-wisp/migrations"
)

// TestFindNote: the brain's note is found for its operator only, also while
// it is still waiting to be written.
func TestFindNote(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, store.Options{Path: filepath.Join(t.TempDir(), "wisp.db"), Migrations: migrations.Main(), Extra: migrations.Go()})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	items := trace.NewDBSink(db, nil)
	defer items.Close()
	m := live.New(live.Config{DB: db, Items: items, Flush: items.Flush})
	now := time.Now()
	put := func(operator string, data any) {
		items.Emit(trace.Item{ID: trace.NewID(now), TS: now, Trace: operator, Type: "brain.note", Data: data})
	}
	put("me", map[string]any{"id": "note-front", "kind": front.NoteAsk, "text": "The Front's record."})
	for range 100 { // the note below waits behind these
		put("me", map[string]any{})
	}
	put("me", front.Note{ID: "note-mine", Thread: "job-a", Kind: front.NoteAsk, Text: "Delete it?", Expires: now})
	n, err := m.FindNote(ctx, "me", "note-mine")
	if err != nil || n.Thread != "job-a" || n.Kind != front.NoteAsk || n.Text != "Delete it?" || !n.Expires.Equal(now) {
		t.Errorf("FindNote = %+v, %v", n, err)
	}
	for _, tc := range []struct{ name, operator, id string }{
		{"another operator's", "them", "note-mine"},
		{"the Front's record", "me", "note-front"},
		{"not a note's id", "me", "tg-7"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if n, err := m.FindNote(ctx, tc.operator, tc.id); err != nil || n.Kind != "" {
				t.Errorf("FindNote = %+v, %v; want none", n, err)
			}
		})
	}
}

// TestReplyAfterRestart: a reply to a question told before a restart shows it
// to the new Front.
func TestReplyAfterRestart(t *testing.T) {
	db := startDB(t, "me")
	p := &post{}
	w := startNews(t, db, p, map[string]*teller{"me": newTeller(false)}, nil)
	w.asks = true
	w.Changed(t.Context()) // the assistant again, with a brain that asks
	w.ask(t, "me")
	waitFor(t, "the question", func() bool { return len(p.news()) == 1 })
	w.stop(t)
	var note string
	if err := db.Read().QueryRowContext(t.Context(), `SELECT json_extract(data, '$.ID') FROM items
		WHERE type = 'brain.note' AND json_extract(data, '$.ID') IS NOT NULL`).Scan(&note); err != nil {
		t.Fatal(err)
	}
	f := newTeller(false)
	f.envs = make(chan string, 16)
	w = startNews(t, db, p, map[string]*teller{"me": f}, nil)
	msg := front.Msg{ID: "tg-yes", Source: "telegram_chat", Text: "yes", ReplyTo: note}
	if _, err := w.Message(t.Context(), "me", msg); err != nil {
		t.Fatal(err)
	}
	for {
		select {
		case env := <-f.envs:
			if !strings.Contains(env, ">yes</msg>") {
				continue // the warm-up, or a turn about something else
			}
			if !strings.Contains(env, `reply_kind="ask" reply_text="News for me?">yes</msg>`) || !strings.Contains(env, "reply_thread=") {
				t.Errorf("the new Front's input:\n%s", env)
			}
			return
		case <-time.After(10 * time.Second):
			t.Fatal("the reply never reached the Front")
		}
	}
}
