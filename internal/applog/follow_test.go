package applog

import (
	"errors"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/trace"
)

func (l *Log) mustItem(t *testing.T, operator string, at time.Time) string {
	t.Helper()
	it := trace.Item{ID: trace.NewID(at), TS: at, Trace: operator, Actor: trace.Actor{Kind: trace.ActorRuntime}, Type: "test"}
	if err := trace.Insert(t.Context(), l.db, it); err != nil {
		t.Fatal(err)
	}
	return it.ID
}

func (l *Log) following(t *testing.T) map[string]Following {
	t.Helper()
	fs, err := l.Following(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]Following{}
	for _, f := range fs {
		out[f.Operator] = f
	}
	return out
}

// A log is followed from the newest item there was at its first snapshot. One
// that was opened before anything followed it is from the start of wisp on.
func TestFollowingBegins(t *testing.T) {
	t.Parallel()
	l, c := newLog(t)
	l.mustItem(t, "alice", c.now().Add(-time.Hour))
	newest := l.mustItem(t, "alice", c.now().Add(-time.Minute))
	l.mustItem(t, "bob", c.now().Add(24*time.Hour)) // the clock was ahead
	l.mustSend(t, "carol", 1)                       // never read
	for _, operator := range []string{"alice", "bob"} {
		if _, err := l.Snapshot(t.Context(), operator, 1); err != nil {
			t.Fatal(err)
		}
	}
	got := l.following(t)
	if f := got["alice"]; f.From != newest || f.At != newest {
		t.Errorf("alice's log is followed from %+v, want %s", f, newest)
	}
	if at := trace.TimeOf(got["bob"].From); !at.Equal(c.now()) {
		t.Errorf("bob's log is followed from %s, want now", at)
	}
	if _, ok := got["carol"]; ok || len(got) != 2 {
		t.Errorf("followed: %+v", got)
	}
	if at, err := l.FollowedTo(t.Context(), "carol"); err != nil || !at.IsZero() {
		t.Errorf("carol's log is read to %s, %v", at, err)
	}

	// Another snapshot moves nothing, and nor does a start.
	c.add(time.Hour)
	l.mustItem(t, "alice", c.now())
	if _, err := l.Snapshot(t.Context(), "alice", 1); err != nil {
		t.Fatal(err)
	}
	if _, err := l.db.Write().ExecContext(t.Context(), `UPDATE app_operators SET follow_from = '', followed = '' WHERE operator = 'bob'`); err != nil {
		t.Fatal(err)
	}
	started := trace.NewID(c.now())
	l.mustItem(t, "bob", c.now().Add(time.Second))
	if err := l.BeginFollowing(t.Context(), started); err != nil {
		t.Fatal(err)
	}
	got = l.following(t)
	if got["alice"].From != newest || got["bob"].From != started {
		t.Errorf("after a start: %+v, want %s and %s", got, newest, started)
	}
}

// The position is stored with the rows or not at all, and a new position alone
// wakes nobody.
func TestFollow(t *testing.T) {
	t.Parallel()
	l, _ := newLog(t)
	if _, err := l.Snapshot(t.Context(), "alice", 1); err != nil {
		t.Fatal(err)
	}
	before := l.following(t)["alice"].At
	broken := errors.New("broken")
	row := Row{Chat: QuickChat, From: FromOperator, Via: "telegram", Ref: "tg-1", Written: l.now(), Text: "hello", Format: "plain", State: StateDone}
	err := l.Follow(t.Context(), "alice", "02", func(tx *Tx) error {
		if _, err := tx.Insert(row); err != nil {
			return err
		}
		return broken
	})
	if rows, _, _ := l.History(t.Context(), "alice", QuickChat, 0, 9); !errors.Is(err, broken) || len(rows) != 0 || l.following(t)["alice"].At != before {
		t.Errorf("after a failure: %v, %d rows, %+v", err, len(rows), l.following(t))
	}
	changed := l.Changed("alice")
	if err := l.Follow(t.Context(), "alice", "02", nil); err != nil {
		t.Fatal(err)
	}
	select {
	case <-changed:
		t.Error("a position alone woke who waits for a change")
	default:
	}
	if err := l.Follow(t.Context(), "alice", "03", func(tx *Tx) error { _, err := tx.Insert(row); return err }); err != nil {
		t.Fatal(err)
	}
	select {
	case <-changed:
	default:
		t.Error("a row woke nobody")
	}
	if at := l.following(t)["alice"].At; at != "03" {
		t.Errorf("read up to %s", at)
	}
}

// Rows of other channels are no messages and no answers of the app, don't count
// as unread, and are no way around a message of the app that waits.
func TestRowsOfOtherChannels(t *testing.T) {
	t.Parallel()
	l, c := newLog(t)
	at := c.now()
	there := Row{Chat: QuickChat, From: FromOperator, Via: "telegram", Ref: "tg-1", Written: at, Text: "hello", Format: "plain", State: StateDone}
	reply := Row{Chat: QuickChat, From: FromAssistant, Via: "telegram", Re: "app-1", Turn: "t1", N: 2, Part: 1, Text: "there", Format: "markdown"}
	first := l.mustInsert(t, "alice", there)[0]
	if s := l.chat(t); s.TakenUpTo != first.ID {
		t.Errorf("taken up to %d, want %d", s.TakenUpTo, first.ID)
	}
	sent := l.mustSend(t, "alice", 1)
	second := there
	second.Ref = "tg-2"
	last := l.mustInsert(t, "alice", second, reply)[0]
	if s := l.chat(t); s.TakenUpTo != first.ID || s.Unread != 0 {
		t.Errorf("while a message of the app waits: %+v", s)
	}
	l.mustWrite(t, "alice", func(tx *Tx) error {
		if _, err := tx.ByRef("tg-1"); !errors.Is(err, ErrNoRow) {
			t.Errorf("a message on Telegram is the app's: %v", err)
		}
		if here, elsewhere, err := tx.Delivered("t2", 1, "app-1"); here || elsewhere || err != nil {
			t.Errorf("an answer on Telegram is one in the app: %t %t %v", here, elsewhere, err)
		}
		if r, err := tx.Asked("app-1"); r.ID != sent.ID || err != nil {
			t.Errorf("asked in %+v, %v", r, err)
		}
		for written, want := range map[time.Time]int{at: 1, at.Add(30 * time.Second): 1, at.Add(time.Hour): 0} {
			if rows, err := tx.Said("tg-1", written); len(rows) != want || err != nil {
				t.Errorf("%d rows said at %s, want %d (%v)", len(rows), written, want, err)
			}
		}
		return tx.Change(sent.ID, func(r *Row) { r.State = StateTaken })
	})
	if s := l.chat(t); s.TakenUpTo != last.ID {
		t.Errorf("once it is taken: %+v, want %d", s, last.ID)
	}
	if yes, err := l.Answered(t.Context(), "alice", "app-1"); yes || err != nil {
		t.Errorf("answered: %t, %v", yes, err)
	}
}

func (l *Log) chat(t *testing.T) Chat {
	t.Helper()
	s, err := l.Snapshot(t.Context(), "alice", 1)
	if err != nil {
		t.Fatal(err)
	}
	return s.Chats[0].Chat
}
