package live_test

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/live"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/store/storetest"
	"github.com/aurimasniekis/go-wisp/internal/trace"
	"github.com/aurimasniekis/go-wisp/migrations"
)

// TestFindNote: the brain's note is found for its operator only, also while
// it is still waiting to be written.
func TestFindNote(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, store.Options{Path: storetest.Path(t), Migrations: migrations.Main(), Extra: migrations.Go()})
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

// TestFindNoteReads: a stored note is found without waiting for what is on its
// way, and a Telegram message's id is looked up not at all.
func TestFindNoteReads(t *testing.T) {
	ctx := t.Context()
	db := startDB(t, "me")
	now := time.Now()
	if err := trace.Insert(ctx, db, trace.Item{ID: trace.NewID(now), TS: now, Trace: "me", Type: "brain.note",
		Data: front.Note{ID: "note-old", Kind: front.NoteTell, Text: "The backup finished."}}); err != nil {
		t.Fatal(err)
	}
	stuck := make(chan struct{})
	defer close(stuck)
	var flushes atomic.Int32
	m := live.New(live.Config{DB: db, Flush: func() { flushes.Add(1); <-stuck }})
	wait, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if n, err := m.FindNote(wait, "me", "note-old"); err != nil || n.Kind != front.NoteTell {
		t.Errorf("a stored note, with a stuck writer: %+v, %v", n, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if n, err := m.FindNote(wait, "me", "tg-7"); err != nil || n.Kind != "" {
		t.Errorf("a Telegram message's id: %+v, %v; want none without a lookup", n, err)
	}
	if got := flushes.Load(); got != 0 {
		t.Errorf("waited for the writer %d times", got)
	}
}

// TestReplyToStoredNote: what the Front is shown of a reply to a note, by what
// became of its question and its job.
func TestReplyToStoredNote(t *testing.T) {
	db := startDB(t, "me")
	f := newTeller(false)
	f.envs = make(chan string, 64)
	w := startNews(t, db, &post{}, map[string]*teller{"me": f}, nil)
	now := time.Now()
	past := now.Add(-time.Hour)
	// Put in after the start, which would tell the news again.
	put := func(kind string, data any) {
		w.items.Emit(trace.Item{ID: trace.NewID(now), TS: now, Trace: "me", Type: kind, Data: data})
	}
	ask := func(id string) {
		put("brain.note", front.Note{ID: id, Thread: "job-old", Kind: front.NoteAsk, Text: "Which milk?", At: past, Expires: past})
	}
	end := func(id, outcome string) { put("brain.ask_end", map[string]any{"note": id, "outcome": outcome}) }
	put("brain.note", front.Note{ID: "gone", Thread: "job-old", Kind: front.NoteTell, Text: "The backup finished.", At: now.Add(-9 * 24 * time.Hour)})
	ask("answered")
	end("answered", "answered")
	ask("held") // open past its time, while the operator's words wait for the job
	ask("dropped")
	end("dropped", "dropped")
	ask("ran-out")
	w.items.Flush()
	for range 100 { // the end below waits behind these
		put("test.filler", map[string]any{})
	}
	end("ran-out", "expired")

	const milk = `reply_kind="ask" reply_text="Which milk?"`
	for _, tc := range []struct{ note, want string }{
		{"gone", `reply_kind="tell" reply_text="The backup finished."`},
		{"answered", milk},
		{"held", milk},
		{"dropped", milk},
		{"ran-out", milk + ` reply_expired="yes"`},
	} {
		t.Run(tc.note, func(t *testing.T) {
			text := "again, about " + tc.note
			msg := front.Msg{ID: "tg-" + tc.note, Source: "telegram_chat", Text: text, ReplyTo: tc.note}
			if _, err := w.Message(t.Context(), "me", msg); err != nil {
				t.Fatal(err)
			}
			got, want := msgLine(t, f.envs, text), " "+tc.want+">"+text+"</msg>"
			// No reply_thread: the brain has no such job.
			if !strings.HasSuffix(got, want) || strings.Contains(got, "reply_thread") {
				t.Errorf("the Front's input has %s, want no reply_thread and it to end in %s", got, want)
			}
		})
	}
}

// msgLine is the line of the Front's input with the message text.
func msgLine(t *testing.T, envs <-chan string, text string) string {
	t.Helper()
	for {
		select {
		case env := <-envs:
			for line := range strings.Lines(env) {
				if strings.Contains(line, ">"+text+"</msg>") {
					return strings.TrimSpace(line)
				}
			}
		case <-time.After(10 * time.Second):
			t.Fatal("the reply never reached the Front")
		}
	}
}

// TestReplyToUnsavedJob: a job the brain has keeps its thread, saved or not.
func TestReplyToUnsavedJob(t *testing.T) {
	db := startDB(t, "me")
	p := &post{}
	f := newTeller(false)
	f.envs = make(chan string, 64)
	w := startNews(t, db, p, map[string]*teller{"me": f}, nil)
	w.asks = true
	w.Changed(t.Context()) // the assistant again, with a brain that asks
	w.ask(t, "me")
	waitFor(t, "the question", func() bool { return len(p.news()) == 1 })
	w.items.Flush()
	var note string
	if err := db.Read().QueryRowContext(t.Context(), `SELECT json_extract(data, '$.ID') FROM items
		WHERE type = 'brain.note' AND json_extract(data, '$.ID') IS NOT NULL`).Scan(&note); err != nil {
		t.Fatal(err)
	}
	// As if the job had not been saved: nothing writes it again while it waits.
	time.Sleep(200 * time.Millisecond)
	if err := db.Tx(t.Context(), "test.unsave", func(tx *store.Tx) error {
		_, err := tx.ExecContext(t.Context(), `DELETE FROM brain_sessions`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Message(t.Context(), "me", front.Msg{ID: "tg-yes", Source: "telegram_chat", Text: "oat", ReplyTo: note}); err != nil {
		t.Fatal(err)
	}
	if got := msgLine(t, f.envs, "oat"); !strings.Contains(got, "reply_thread=") {
		t.Errorf("the Front's input has %s, want the job's thread", got)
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

// TestFindNoteTwoEnds: a question with two ends, in either order, is expired
// when one of them is expired.
func TestFindNoteTwoEnds(t *testing.T) {
	ctx := t.Context()
	db := startDB(t, "me")
	m := live.New(live.Config{DB: db})
	now := time.Now()
	past := now.Add(-time.Hour)
	put := func(typ string, data any) {
		if err := trace.Insert(ctx, db, trace.Item{ID: trace.NewID(now), TS: now, Trace: "me", Type: typ, Data: data}); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name string
		ends []string
	}{
		{"answered, then expired", []string{"answered", "expired"}},
		{"expired, then answered", []string{"expired", "answered"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := "two-ends-" + strings.ReplaceAll(tc.name, " ", "-")
			put("brain.note", front.Note{ID: id, Thread: "job-a", Kind: front.NoteAsk, Text: "Which milk?", At: past, Expires: past})
			for _, outcome := range tc.ends {
				put("brain.ask_end", map[string]any{"note": id, "outcome": outcome})
			}
			n, err := m.FindNote(ctx, "me", id)
			if err != nil || !n.Expired {
				t.Errorf("FindNote = %+v, %v; want Expired", n, err)
			}
		})
	}
}
