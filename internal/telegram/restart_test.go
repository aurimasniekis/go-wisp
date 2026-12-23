package telegram

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/telegram/td"
)

// A look that a closing gateway cuts short leaves what it was about to ask for
// to the next.
func TestCutLookReleases(t *testing.T) {
	f := newGateway(t, nil)
	for _, id := range []string{"tg-31", "tg-32"} {
		f.g.emit("me", "", SourceChat, itemInbox, map[string]any{"message": id, "account": int64(wispUser), "kind": "text", "user": int64(samUser)})
	}
	f.client.read = func(id int64) error {
		if id == 32 {
			f.g.Close()
		}
		return errors.New("unreachable")
	}
	f.g.recover(t.Context(), f.a.Operators()[0], samUser)
	for _, id := range []string{"tg-31", "tg-32"} {
		if f.g.cfg.claims.has(claim{wispUser, "me", id}) {
			t.Errorf("%s is still claimed", id)
		}
	}
}

// What the assistants were answering at the stop comes first, then what the
// stop left waiting, then what arrived meanwhile. A call does not wait.
func TestHeldBehindWhatWaits(t *testing.T) {
	f := unresolved(t)
	f.a.resumed = make(chan struct{})
	old := textMessage(31, samUser, "older")
	f.client.history = map[int64]td.Update{31: old}
	f.g.emit("me", "", SourceChat, itemInbox, map[string]any{"message": "tg-31", "account": int64(wispUser), "kind": "text", "user": int64(samUser)})
	f.g.Handle(t.Context(), textMessage(32, samUser, "newer"))
	f.resolve(t)
	f.g.Handle(t.Context(), textMessage(33, samUser, "newest"))
	f.g.Handle(t.Context(), callUpdate(testCall, samUser, false, map[string]any{"@type": "callStatePending"}))
	eventually(t, "the call", func() bool { return len(f.a.itemsOf("telegram.call")) > 0 })
	time.Sleep(50 * time.Millisecond)
	if got := f.texts(); len(got) != 0 {
		t.Fatalf("before the resume: %q", got)
	}
	close(f.a.resumed)
	eventually(t, "all three", func() bool { return len(f.texts()) == 3 })
	if got := f.texts(); !slices.Equal(got, []string{"older", "newer", "newest"}) {
		t.Errorf("order %q", got)
	}
}

// A Resolve before the setup is loaded has not found anybody.
func TestResolveBeforeSetup(t *testing.T) {
	f := unresolved(t)
	f.a.unready = true
	f.g.Handle(t.Context(), textMessage(11, samUser, "hello"))
	f.resolve(t)
	if f.g.Handle(t.Context(), textMessage(12, samUser, "again")); len(f.a.itemsOf("telegram.ignored")) != 0 {
		t.Fatalf("ignored %+v", f.a.itemsOf("telegram.ignored"))
	}
	f.a.mu.Lock()
	f.a.unready = false
	f.a.mu.Unlock()
	f.resolve(t)
	eventually(t, "both", func() bool { return len(f.texts()) == 2 })
}

// What is held when wisp stops is asked for at the next start, once.
func TestHeldLostAtAStop(t *testing.T) {
	f := unresolved(t)
	f.g.Handle(t.Context(), textMessage(11, samUser, "private words"))
	f.g.Handle(t.Context(), textMessage(12, stranger, "buy now"))
	f.g.Close()
	f.noContent(t, "private words")
	next := func() *Gateway {
		g := NewGateway(GatewayConfig{Client: f.client, Assistants: f.a})
		f.a.mu.Lock()
		f.a.g = g
		f.a.mu.Unlock()
		t.Cleanup(g.Close)
		if err := g.Resolve(context.Background()); err != nil {
			t.Fatal(err)
		}
		return g
	}
	next()
	eventually(t, "the line", func() bool { return len(f.a.itemsOf(itemMissed)) == 1 })
	next()
	time.Sleep(100 * time.Millisecond)
	if s := f.client.snapshot().sent; !slices.Equal(s, []string{missedLine}) {
		t.Errorf("sent %q", s)
	}
}

// While an assistant is still starting a call is declined, and what a stop left
// waits for it however long that takes.
func TestSlowFirstStart(t *testing.T) {
	old := holdFor
	holdFor = 20 * time.Millisecond
	t.Cleanup(func() { holdFor = old })
	f := unresolved(t)
	f.a.starting, f.a.resumed = true, make(chan struct{})
	f.resolve(t)
	f.g.Handle(t.Context(), textMessage(11, samUser, "hello"))
	f.g.Handle(t.Context(), callUpdate(testCall, samUser, false, map[string]any{"@type": "callStatePending"}))
	if c := f.a.itemsOf("telegram.call"); len(c) != 1 || data(c[0])["reason"] != "the assistant is still starting" {
		t.Fatalf("call %+v", c)
	}
	// The caller is told why, once, also when the call is reported again; a
	// stranger isn't told anything.
	f.g.Handle(t.Context(), callUpdate(testCall, samUser, false, map[string]any{"@type": "callStatePending"}))
	f.g.Handle(t.Context(), callUpdate(testCall+1, stranger, false, map[string]any{"@type": "callStatePending"}))
	eventually(t, "the line", func() bool { return len(f.client.snapshot().sent) == 1 })
	time.Sleep(5 * holdFor)
	if s := f.client.snapshot().sent; len(s) != 1 || !strings.Contains(fmt.Sprint(s[0]), startingLine) {
		t.Errorf("sent %q", s)
	}
	if got := f.texts(); len(got) != 0 {
		t.Fatalf("not waited for: %q", got)
	}
	f.a.mu.Lock()
	f.a.starting = false
	f.a.mu.Unlock()
	close(f.a.resumed)
	eventually(t, "the message", func() bool { return len(f.texts()) == 1 })
}

// A message that the gateway before releases while this one is still reading
// what a stop left is taken in by this one.
func TestReleasedWhileReading(t *testing.T) {
	f := unresolved(t)
	f.client.history = map[int64]td.Update{31: textMessage(31, samUser, "released"), 32: textMessage(32, samUser, "read slowly")}
	for _, id := range []string{"tg-31", "tg-32"} {
		f.g.emit("me", "", SourceChat, itemInbox, map[string]any{"message": id, "account": int64(wispUser), "kind": "text", "user": int64(samUser)})
	}
	held := claim{wispUser, "me", "tg-31"}
	if !f.g.cfg.claims.take(held) {
		t.Fatal("claimed already")
	}
	reading, goOn := make(chan struct{}), make(chan struct{})
	var once sync.Once
	f.client.read = func(id int64) error {
		if id == 32 {
			once.Do(func() { close(reading) })
			<-goOn
		}
		return nil
	}
	resolved := make(chan struct{})
	go func() { defer close(resolved); f.resolve(t) }()
	<-reading
	f.g.cfg.claims.release(&Gateway{}, held) // the one before
	time.Sleep(lookAfter + 200*time.Millisecond)
	close(goOn)
	<-resolved
	eventually(t, "both", func() bool { return len(f.texts()) == 2 })
}
