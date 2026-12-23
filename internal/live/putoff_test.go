package live_test

import (
	"context"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/assistant"
	"github.com/aurimasniekis/go-wisp/internal/brain"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/live"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/store"
)

// idleStart starts an assistant with no Docker and no model.
func idleStart(ctx context.Context, d setup.Data, o assistant.Options) (*assistant.Assistant, error) {
	o.FrontStart = func(context.Context, string, string) (front.Session, error) { return echo{}, nil }
	o.StartBrain = func(context.Context, setup.Data, assistant.Lookup) (brain.Engine, func() error, error) {
		return idleBrain{}, func() error { return nil }, nil
	}
	return assistant.Start(ctx, d, o)
}

// account is the Telegram account the manager has for the operator me.
func account(m *live.Manager) string {
	for _, o := range m.Configured() {
		if o.ID == "me" {
			return o.Telegram
		}
	}
	return ""
}

// startTold starts a manager for the operator me that says on told that the
// accounts are to be looked up again.
func startTold(t *testing.T, db *store.DB, c *clock) (m *live.Manager, told chan struct{}) {
	t.Helper()
	told = make(chan struct{}, 8)
	m = live.New(live.Config{DB: db, Lookup: apiKey, Start: idleStart, After: c.After, Now: c.Now,
		Started: func() { told <- struct{}{} }})
	t.Cleanup(func() {
		if err := m.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := m.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond) // the warm-up
	return m, told
}

// TestToldAfterPutOffChange: a change that a call put off is followed, once
// the call's end has applied it, by another look for the accounts.
func TestToldAfterPutOffChange(t *testing.T) {
	db := startDB(t, "me")
	m, told := startTold(t, db, newClock())
	if _, err := m.SetLive(t.Context(), "me", "telegram_call", true); err != nil {
		t.Fatal(err)
	}
	setAccount(t, db, "@sam_example")
	m.Changed(t.Context())
	if got := account(m); got != "" {
		t.Fatalf("during the call the account is %q", got)
	}
	select {
	case <-told:
		t.Fatal("told during the call")
	default:
	}
	if _, err := m.SetLive(t.Context(), "me", "telegram_call", false); err != nil {
		t.Fatal(err)
	}
	select {
	case <-told:
	case <-time.After(5 * time.Second):
		t.Fatal("not told of the change")
	}
	if got := account(m); got != "@sam_example" {
		t.Errorf("the account is %q", got)
	}
}

// TestSetupLoadFails: a change whose setup can't be loaded leaves the
// assistants as they are and is tried again.
func TestSetupLoadFails(t *testing.T) {
	db := startDB(t, "me")
	c := newClock()
	m, told := startTold(t, db, c)
	setAccount(t, db, "@sam_example")
	doc := func(query string, args ...any) string {
		t.Helper()
		var s string
		if err := db.Write().QueryRowContext(t.Context(), query, args...).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	good := doc(`SELECT doc FROM resources WHERE kind = ? AND id = 'me'`, setup.KindOperator)
	const set = `UPDATE resources SET doc = ? WHERE kind = ? AND id = 'me' RETURNING doc`
	doc(set, `{"telegram":5}`, setup.KindOperator)
	m.Changed(t.Context())
	if _, ok := m.Source("me", "telegram_chat"); !ok {
		t.Fatal("no assistant after a setup that can't be loaded")
	}
	c.pass(c.next(t)) // it still can't
	again := c.next(t)
	doc(set, good, setup.KindOperator)
	c.pass(again)
	select {
	case <-told:
	case <-time.After(5 * time.Second):
		t.Fatal("the change isn't tried again")
	}
	if got := account(m); got != "@sam_example" {
		t.Errorf("the account is %q", got)
	}
}
