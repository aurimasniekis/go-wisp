package live_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/live"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/trace"
	"github.com/aurimasniekis/go-wisp/internal/webchat"
)

// leaving is a gateway whose send fails as its account goes away.
type leaving struct {
	gone bool
	// stays keeps the account although the send failed.
	stays bool
}

func (*leaving) Channel() string { return "telegram" }

func (g *leaving) Deliver(context.Context, persona.Operator, front.Delivery, string) error {
	g.gone = !g.stays
	return errors.New("the client is closed")
}

func TestSendFailsAsAccountGoes(t *testing.T) {
	for _, c := range []struct {
		name, target string
		stays        bool
		redirected   bool
		notSent      bool
	}{
		{name: "the account is gone", target: "telegram_chat", redirected: true},
		{name: "nothing was sent", target: "telegram_chat", redirected: true, notSent: true},
		{name: "the account is still there", target: "telegram_chat", stays: true},
		// Its text companion is tried next, and that is redirected.
		{name: "a call", target: "telegram_call"},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := &leaving{stays: c.stays}
			web := webchat.New("web")
			var items []trace.Item
			f := &live.Fallback{Of: "telegram", Calls: []string{"telegram_call"}, Web: web,
				Record:  func(it trace.Item) { items = append(items, it) },
				Account: func(string) (live.Gateway, bool) { return g, !g.gone },
				NotSent: func(error) bool { return c.notSent }}
			err := f.Deliver(t.Context(), persona.Operator{ID: "me"}, front.Delivery{Kind: "send", Target: c.target, Text: "There are 12."}, "t1")
			got := redirects(web)
			if !c.redirected {
				if err == nil || len(got) != 0 || len(items) != 0 {
					t.Fatalf("err %v, web chat %+v, items %d", err, got, len(items))
				}
				return
			}
			// A send that may have reached Telegram: the line says so.
			want := "There are 12.\n\n(This may also have arrived on Telegram.)"
			if c.notSent {
				want = "There are 12."
			}
			if err != nil || len(got) != 1 || got[0].Text != want || len(items) != 1 {
				t.Fatalf("err %v, web chat %+v, items %d", err, got, len(items))
			}
			if data, _ := json.Marshal(items[0].Data); !strings.Contains(string(data), `"error":"the client is closed"`) {
				t.Errorf("the item: %s", data)
			}
		})
	}
}

// kept records a redirected message of operator, said ago.
func kept(t *testing.T, db *store.DB, operator string, ago time.Duration, data any) {
	t.Helper()
	at := time.Now().Add(-ago)
	if err := trace.Insert(t.Context(), db, trace.Item{ID: trace.NewID(at), TS: at, Trace: operator, Type: "gateway.redirect",
		Source: "telegram_chat", Data: data}); err != nil {
		t.Fatal(err)
	}
}

func line(text string) map[string]any {
	return map[string]any{"id": text, "channel": "telegram", "text": text}
}

func restored(t *testing.T, db *store.DB, operator string) (out []string) {
	t.Helper()
	web := webchat.New("web")
	if err := live.Restore(t.Context(), db, web, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	msgs, _ := web.Messages(operator, 0)
	for _, m := range msgs {
		out = append(out, m.Text)
	}
	return out
}

func TestRestoreLimitPerOperator(t *testing.T) {
	db := startDB(t, "me")
	kept(t, db, "me", time.Hour, line("mine"))
	for i := range 2000 {
		kept(t, db, "other", time.Minute-time.Duration(i)*time.Millisecond, line(fmt.Sprint(i)))
	}
	if got := restored(t, db, "me"); len(got) != 1 || got[0] != "mine" {
		t.Errorf("mine: %v", got)
	}
	got := restored(t, db, "other")
	if len(got) != 500 || got[0] != "1500" || got[499] != "1999" {
		t.Errorf("other: %d lines", len(got))
	}
}

func TestRestoreSkipsUnreadable(t *testing.T) {
	db := startDB(t, "me")
	kept(t, db, "me", 3*time.Minute, line("before"))
	kept(t, db, "me", 2*time.Minute, "not an object")
	kept(t, db, "me", 90*time.Second, map[string]any{})
	kept(t, db, "me", time.Minute, line("after"))
	out := &logs{}
	web := webchat.New("web")
	if err := live.Restore(t.Context(), db, web, slog.New(slog.NewTextHandler(out, nil))); err != nil {
		t.Fatal(err)
	}
	var got []string
	msgs, _ := web.Messages("me", 0)
	for _, m := range msgs {
		got = append(got, m.Text)
	}
	if fmt.Sprint(got) != "[before after]" {
		t.Errorf("restored %v", got)
	}
	if n := out.count("level=WARN"); n != 2 {
		t.Errorf("%d warnings, want one for each message left out", n)
	}
}

func TestRestoreOnlyRecent(t *testing.T) {
	db := startDB(t, "me")
	kept(t, db, "me", 7*24*time.Hour+time.Minute, line("old"))
	kept(t, db, "me", 7*24*time.Hour-time.Minute, line("recent"))
	if got := restored(t, db, "me"); fmt.Sprint(got) != "[recent]" {
		t.Errorf("restored %v", got)
	}
}
