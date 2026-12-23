package live_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/live"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

// A message the Front was given three times without answering is dropped: the
// operator is told, once. Records of turns that never started are no tries.
func TestDroppedAfterThreeTries(t *testing.T) {
	db := startDB(t, "me")
	at := time.Now().Add(-time.Minute)
	insert := func(id, short string) {
		t.Helper()
		data := map[string]any{"id": id, "text": "remind me " + id}
		if short != "" {
			data["short"] = short
		}
		at = at.Add(time.Millisecond)
		if err := trace.Insert(t.Context(), db, trace.Item{ID: trace.NewID(at), TS: at, Trace: "me", Type: "operator.message",
			Source: "telegram_chat", Data: data}); err != nil {
			t.Fatal(err)
		}
	}
	for range 3 {
		insert("tg-1", "m1") // cut each time
	}
	for range 3 {
		insert("tg-2", "") // never began
	}
	w := runWisp(t, db, reminder{}, nil)
	waitFor(t, "both messages", func() bool { return len(w.delivered()) >= 2 })
	got := map[string]string{}
	for _, d := range w.delivered() {
		got[d.Re] = d.Text
	}
	if !strings.Contains(got["tg-1"], "Please send it again") || got["tg-2"] != "I will." {
		t.Errorf("told %q", got)
	}
	w.stop(t)
	w = runWisp(t, db, reminder{}, nil)
	w.Resumed()
	if again := w.delivered(); len(again) != 0 {
		t.Errorf("told again: %+v", again)
	}
}

// Kept says that the Front has a message a stop cut; one no assistant took is
// not kept.
func TestKept(t *testing.T) {
	db := startDB(t, "me")
	sess := newThinker()
	w := runWisp(t, db, sess, nil)
	cut := make(chan error)
	go func() {
		_, err := w.Message(context.Background(), "me", front.Msg{ID: "tg-1", Source: "telegram_chat", Text: "hi"})
		cut <- err
	}()
	<-sess.thinking
	w.stop(t)
	if err := <-cut; !live.Cut(err) || !live.Kept(err) {
		t.Errorf("a cut turn: cut %v, kept %v: %v", live.Cut(err), live.Kept(err), err)
	}
	_, err := w.Message(context.Background(), "me", front.Msg{ID: "tg-2", Source: "telegram_chat", Text: "hi"})
	if !live.Cut(err) || live.Kept(err) {
		t.Errorf("no assistant: cut %v, kept %v: %v", live.Cut(err), live.Kept(err), err)
	}
}
