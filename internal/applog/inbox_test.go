package applog

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/store"
)

// TestOpen: the oldest message without its answer comes first, and a row
// stored while the clock was ahead is as old as the next one that wasn't.
func TestOpen(t *testing.T) {
	t.Parallel()
	l, clk := newLog(t)
	open := func() (Row, time.Duration) {
		t.Helper()
		r, age, err := l.Open(t.Context(), "me")
		if err != nil {
			t.Fatal(err)
		}
		return r, age
	}
	if _, _, err := l.Open(t.Context(), "me"); !errors.Is(err, ErrNoRow) {
		t.Fatalf("empty: %v", err)
	}
	clk.add(48 * time.Hour) // the clock is ahead
	ahead := l.mustSend(t, "me", 1)
	clk.add(-48 * time.Hour)
	if r, age := open(); r.ID != ahead.ID || age != 0 {
		t.Errorf("alone and ahead: row %d, %v", r.ID, age)
	}
	next := l.mustSend(t, "me", 2)
	clk.add(3 * time.Hour)
	if r, age := open(); r.ID != ahead.ID || age != 3*time.Hour {
		t.Errorf("ahead of the next: row %d, %v", r.ID, age)
	}
	l.mustWrite(t, "me", func(tx *Tx) error {
		return tx.Change(ahead.ID, func(r *Row) { r.State = StateFailed })
	})
	if r, age := open(); r.ID != next.ID || age != 3*time.Hour || r.Ref != "app-2" {
		t.Errorf("the next: %+v, %v", r, age)
	}
	l.mustWrite(t, "me", func(tx *Tx) error {
		return tx.Change(next.ID, func(r *Row) { r.State = StateTaken })
	})
	if r, _ := open(); r.ID != next.ID {
		t.Errorf("a taken message isn't open: %+v", r)
	}
	if ops, err := l.Senders(t.Context()); err != nil || !slices.Equal(ops, []string{"me"}) {
		t.Errorf("senders %q, %v", ops, err)
	}
}

// Operators who only read the app's log haven't sent.
func TestSendersOnlySent(t *testing.T) {
	t.Parallel()
	l, _ := newLog(t)
	l.mustInsert(t, "reader", answer("Hello."))
	if ops, err := l.Senders(t.Context()); err != nil || len(ops) != 0 {
		t.Errorf("senders %q, %v", ops, err)
	}
}

func TestInboxUsesIndexes(t *testing.T) {
	t.Parallel()
	l, _ := newLog(t)
	for _, tt := range []struct {
		query, index string
		args         []any
	}{
		{openRowQuery, "app_messages_open", []any{"me"}},
		{refQuery, "app_messages_ref", []any{"me", "app-1"}},
		{deliveredQuery, "app_messages_delivery", []any{"me", "t-1", 1}},
		{answeredQuery, "app_messages_re", []any{"me", "app-1", ""}},
	} {
		if plan := queryPlan(t, l.db, tt.query, tt.args); !strings.Contains(plan, tt.index) || strings.Contains(plan, "SCAN app_messages") {
			t.Errorf("%s:\n%s", tt.query, plan)
		}
	}
}

// TestAcceptChecks: a send its check refuses stores nothing and leaves the
// client id free; a repeat isn't checked.
func TestAcceptChecks(t *testing.T) {
	t.Parallel()
	l, clk := newLog(t)
	no := errors.New("no")
	s := Send{ClientID: 1, Chat: QuickChat, Written: clk.now(), Text: "hi", Format: "plain",
		Check: func(context.Context, *store.Tx) error { return no }}
	if _, _, err := l.Accept(t.Context(), "me", s); !errors.Is(err, no) {
		t.Fatalf("refused: %v", err)
	}
	if _, ok, err := l.Sent(t.Context(), "me", 1); ok || err != nil {
		t.Errorf("a refused send was stored: %v", err)
	}
	first := l.mustSend(t, "me", 1)
	if a, repeat, err := l.Accept(t.Context(), "me", s); err != nil || !repeat || a.ID != first.ID {
		t.Errorf("a repeat: %+v %v %v", a, repeat, err)
	}
}
