package live_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/assistant"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/live"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/store/storetest"
	"github.com/aurimasniekis/go-wisp/internal/trace"
	"github.com/aurimasniekis/go-wisp/migrations"
)

// TestResume: after a restart, a message and a brain note that wisp
// stopped before answering are answered once the gateway is back; what was
// answered, what is old and a call's words are not; and a second restart
// gives nothing again.
func TestResume(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, store.Options{Path: storetest.Path(t), Migrations: migrations.Main(), Extra: migrations.Go()})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	d := setup.Default()
	d.Operators = []persona.Operator{{ID: "me", Name: "Sam Example", Telegram: "@sam_example"}}
	if _, err := setup.Seed(ctx, setup.NewStores(db), d, "test"); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	put := func(ago time.Duration, typ, source string, data any) {
		t.Helper()
		at := now.Add(-ago)
		if err := trace.Insert(ctx, db, trace.Item{ID: trace.NewID(at), TS: at, Trace: "me", Type: typ, Source: source, Data: data}); err != nil {
			t.Fatal(err)
		}
	}
	put(time.Hour, "operator.message", "telegram_chat", map[string]any{"id": "tg-old", "text": "an hour ago"})
	put(3*time.Minute, "operator.message", "telegram_chat", map[string]any{"id": "tg-6", "text": "answered"})
	put(3*time.Minute-time.Second, "front.block", "telegram_chat", map[string]any{"kind": "reply", "re": "tg-6", "text": "yes"})
	put(2*time.Minute, "operator.message", "telegram_call", map[string]any{"id": "call-1", "text": "words in a call"})
	wrote := now.Add(-time.Minute)
	put(time.Minute, "operator.message", "telegram_chat", map[string]any{"id": "tg-7", "text": "what is the reviewer working on?", "at": wrote, "reply_to": "note-9", "forwarded": true, "by_other": true})
	// A note the brain withdrew when it asked for advice never reached the Front: not given at a restart.
	put(55*time.Second, "brain.note", "", front.Note{ID: "note-0", Kind: front.NoteTell, Text: "I couldn't do it."})
	put(54*time.Second, "brain.advice", "", map[string]any{"problem": "search failed", "withdrawn": []string{"note-0"}})
	put(50*time.Second, "brain.note", "", front.Note{ID: "note-1", Kind: front.NoteTell, Text: "The backup finished."})
	// Nor is a reminder of a question that ran out or was answered.
	put(45*time.Second, "brain.note", "", front.Note{ID: "ask-1", Kind: front.NoteAsk, Text: "Which shop?", Expires: now.Add(time.Hour)})
	put(44*time.Second, "brain.ask_end", "", map[string]any{"note": "ask-1", "outcome": "answered"})
	put(43*time.Second, "brain.note", "", front.Note{ID: "rem-1", Kind: front.NoteTell, Reminds: "ask-1", Text: "Still open: which shop?"})
	put(42*time.Second, "brain.note", "", front.Note{ID: "ask-2", Kind: front.NoteAsk, Text: "Which day?", Expires: now.Add(-time.Second)})
	put(41*time.Second, "brain.note", "", front.Note{ID: "rem-2", Kind: front.NoteTell, Reminds: "ask-2", Text: "Still open: which day?"})
	// That a job waited is stale.
	put(40*time.Second, "brain.note", "", front.Note{ID: "wait-1", Kind: front.NoteTell, Waiting: true, Text: "It waits."})

	sess := &script{answers: []string{
		`<reply to="telegram_chat" re="m1">Sorry, it slipped: the reviewer works on PR 12.</reply>`,
		`<send to="telegram_chat" re="n1">The backup finished.</send>`,
	}}
	start := func(items trace.Sink) *live.Manager {
		return live.New(live.Config{DB: db, Items: items, Start: func(ctx context.Context, d setup.Data, o assistant.Options) (*assistant.Assistant, error) {
			o.FrontStart = func(context.Context, string, string) (front.Session, error) { return sess, nil }
			return assistant.Start(ctx, d, o)
		}})
	}
	items := trace.NewDBSink(db, nil)
	m := start(items)
	if err := m.Start(ctx); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond) // the gateway comes back later
	g := &gateway{}
	m.AddGateway(g)
	deadline := time.Now().Add(10 * time.Second)
	for {
		g.mu.Lock()
		n := len(g.got)
		g.mu.Unlock()
		if n >= 2 || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	_ = m.Close()
	items.Close()
	g.mu.Lock()
	got := g.got
	g.mu.Unlock()
	if len(got) != 2 || !strings.Contains(got[0].Text, "PR 12") || got[0].Re != "tg-7" || got[1].Text != "The backup finished." {
		t.Fatalf("delivered: %+v", got)
	}
	// Given again, it still counts from when it was written.
	var given int
	var first, last string
	if err := db.Read().QueryRowContext(ctx, `SELECT count(*), min(json_extract(data, '$.at')), max(json_extract(data, '$.at')) FROM items
		WHERE type = 'operator.message' AND json_extract(data, '$.id') = 'tg-7'`).Scan(&given, &first, &last); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{first, last} {
		if at, err := time.Parse(time.RFC3339Nano, s); err != nil || !at.Equal(wrote) || given != 2 {
			t.Errorf("the message given again (%d items) is from %s, want %v", given, s, wrote)
		}
	}
	// Nor whose words they are.
	var theirs int
	if err := db.Read().QueryRowContext(ctx, `SELECT count(*) FROM items
		WHERE type = 'operator.message' AND json_extract(data, '$.forwarded') AND json_extract(data, '$.by_other')`).Scan(&theirs); err != nil || theirs != 2 {
		t.Errorf("%d of the message's items say who wrote it (%v)", theirs, err)
	}
	// Nor is it forgotten that it was a reply.
	var replies int
	if err := db.Read().QueryRowContext(ctx, `SELECT count(*) FROM items
		WHERE type = 'operator.message' AND json_extract(data, '$.reply_to') = 'note-9'`).Scan(&replies); err != nil || replies != 2 {
		t.Errorf("%d of the message's items say what it replied to (%v)", replies, err)
	}
	sess.mu.Lock()
	for _, env := range sess.seen {
		if strings.Contains(env, "couldn't do it") {
			t.Errorf("a withdrawn note was given to the Front:\n%s", env)
		}
	}
	sess.mu.Unlock()

	// Answered now: a second restart gives nothing.
	items2 := trace.NewDBSink(db, nil)
	defer items2.Close()
	m2 := start(items2)
	defer m2.Close()
	g2 := &gateway{}
	m2.AddGateway(g2)
	if err := m2.Start(ctx); err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond)
	g2.mu.Lock()
	defer g2.mu.Unlock()
	if len(g2.got) != 0 {
		t.Errorf("given again: %+v", g2.got)
	}
}
