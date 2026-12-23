package applog

import (
	"errors"
	"io/fs"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/migrations"
)

// call is an inner row as the follower makes them.
func call(ref string) Row {
	return Row{Kind: KindToolCall, Chat: QuickChat, From: FromBrain, Ref: ref, Job: "j1"}
}

func (l *Log) mustInner(t *testing.T, operator string, r Row, in Inner) (out Row) {
	t.Helper()
	l.mustWrite(t, operator, func(tx *Tx) (err error) {
		out, err = tx.InsertInner(r, in)
		return err
	})
	return out
}

// Inner rows are in no page, count and event of who doesn't ask for them.
func TestInnerRowsAreAskedFor(t *testing.T) {
	t.Parallel()
	l, _ := newLog(t)
	l.mustSend(t, "alice", 1)
	l.mustInsert(t, "alice", answer("one"))
	for i := range 1000 {
		l.mustInner(t, "alice", call(strings.Repeat("x", i+1)), Inner{Tool: &InnerTool{Name: "Bash"}})
	}
	last := l.mustInsert(t, "alice", answer("two"))[0].ID

	s, err := l.Snapshot(t.Context(), "alice", 50)
	if err != nil {
		t.Fatal(err)
	}
	if c := s.Chats[0]; !slices.Equal(ids(c.Rows), []int64{1, 2, last}) || c.HasMore || c.Unread != 2 {
		t.Errorf("snapshot: rows %v, more %t, %d unread", ids(c.Rows), c.HasMore, c.Unread)
	}
	rows, more, err := l.History(t.Context(), "alice", QuickChat, last, 2)
	if err != nil || !slices.Equal(ids(rows), []int64{1, 2}) || more {
		t.Errorf("history: %v, more %t, %v", ids(rows), more, err)
	}
	rows, more, err = l.AllHistory(t.Context(), "alice", QuickChat, last, 200)
	if err != nil || len(rows) != 200 || !more || slices.ContainsFunc(rows, func(r Row) bool { return r.Kind != KindToolCall }) {
		t.Errorf("history with inner rows: %d rows, more %t, %v", len(rows), more, err)
	}
	p := l.mustAfter(t, "alice", Start, 100)
	if p.Next != s.Cursor || p.More || slices.ContainsFunc(p.Events, func(e Event) bool { return e.Message != nil && e.Message.Kind != KindMessage }) {
		t.Errorf("events up to %s, want %s: %+v", p.Next, s.Cursor, p.Events)
	}
	p, err = l.AllAfter(t.Context(), "alice", Start, 100)
	if err != nil || !p.More || len(p.Events) != 100 {
		t.Errorf("events with inner rows: %d, more %t, %v", len(p.Events), p.More, err)
	}
}

// A row that one transaction or several change is written and told once for each
// transaction, and a page has only its last event.
func TestInnerChanges(t *testing.T) {
	t.Parallel()
	l, c := newLog(t)
	set := func(state string) func(*Inner) bool {
		return func(in *Inner) bool { in.Session.State = state; return true }
	}
	at := func(n int) string { return Stamp(c.now().Add(time.Duration(n)*time.Second), "x") }
	r := l.mustInner(t, "alice", Row{Kind: KindSessionStart, Chat: QuickChat, From: FromBrain, Ref: "s1", Job: "j1", ChangedBy: at(0)},
		Inner{Session: &InnerSession{State: SessionQueued}})
	change := func(by string, states ...string) {
		t.Helper()
		l.mustWrite(t, "alice", func(tx *Tx) error {
			for _, s := range states {
				if _, err := tx.ChangeInner(r.ID, by, set(s)); err != nil {
					return err
				}
				by += "x"
			}
			return nil
		})
	}
	shows := func(state string, rev int64) {
		t.Helper()
		got, err := l.Row(t.Context(), "alice", r.ID)
		if err != nil || got.Rev != rev || !strings.Contains(got.Inner, `"`+state+`"`) {
			t.Errorf("rev %d, %s, %v; want %s, rev %d", got.Rev, got.Inner, err, state, rev)
		}
	}
	change(at(2), SessionWorking, SessionWaiting, SessionWorking)
	shows(SessionWorking, 2)
	change(at(1), SessionQueued) // older than what it says
	shows(SessionWorking, 2)
	change(at(3), SessionWorking) // nothing new
	shows(SessionWorking, 2)
	change(at(2)+"y", SessionQueued) // older than the item that changed nothing
	shows(SessionWorking, 2)
	change(at(4), SessionEnded)
	shows(SessionEnded, 3)

	p, err := l.AllAfter(t.Context(), "alice", Start, 100)
	if err != nil || len(p.Events) != 1 || p.Events[0].Message.Rev != 3 {
		t.Errorf("events: %+v, %v", p.Events, err)
	}
	l.mustWrite(t, "alice", func(tx *Tx) error {
		_, err := tx.tx.ExecContext(t.Context(), "DELETE FROM app_messages")
		return err
	})
	change(at(5), SessionWorking)
	if _, err := l.Row(t.Context(), "alice", r.ID); !errors.Is(err, ErrNoRow) {
		t.Errorf("a removed row is back: %v", err)
	}
}

// Inner rows are of no use to what looks for a message.
func TestInnerRowsAreNoMessages(t *testing.T) {
	t.Parallel()
	l, _ := newLog(t)
	l.mustInner(t, "alice", call("r1"), Inner{Tool: &InnerTool{Name: "Bash"}})
	l.mustWrite(t, "alice", func(tx *Tx) error {
		if _, err := tx.ByRef("r1"); !errors.Is(err, ErrNoRow) {
			t.Errorf("by ref: %v", err)
		}
		if _, err := tx.Asked("r1"); !errors.Is(err, ErrNoRow) {
			t.Errorf("asked: %v", err)
		}
		if made, err := tx.Made("r1"); made || err != nil {
			t.Errorf("made: %t, %v", made, err)
		}
		if _, err := tx.InnerByRef(KindTask, "r1"); !errors.Is(err, ErrNoRow) {
			t.Errorf("another kind: %v", err)
		}
		if id, err := tx.InnerByRef(KindToolCall, "r1"); id != 1 || err != nil {
			t.Errorf("the call: %d, %v", id, err)
		}
		return nil
	})
}

// A job's counts outlive its rows and are as they were left.
func TestThreads(t *testing.T) {
	t.Parallel()
	l, c := newLog(t)
	want := Thread{Via: "telegram", Session: 7, StartedAt: c.now().Truncate(time.Millisecond).UTC(), Tools: 3, ActiveMS: 41230, TurnEnd: "x"}
	l.mustWrite(t, "alice", func(tx *Tx) error {
		if _, err := tx.Thread("j1"); !errors.Is(err, ErrNoRow) {
			t.Errorf("before: %v", err)
		}
		th, err := tx.AddThread("j1", "telegram")
		*th = want
		return err
	})
	l.mustWrite(t, "alice", func(tx *Tx) error {
		th, err := tx.Thread("j1")
		if err != nil {
			return err
		}
		th.StartedAt = th.StartedAt.UTC()
		if *th != want {
			t.Errorf("%+v, want %+v", *th, want)
		}
		return nil
	})
	for operator, want := range map[string]bool{"alice": true, "bob": false} {
		if has, err := l.HasThread(t.Context(), operator, "j1"); has != want || err != nil {
			t.Errorf("%s: %t, %v", operator, has, err)
		}
	}
}

// Inner rows begin once, and a later open knows it.
func TestBeginInner(t *testing.T) {
	t.Parallel()
	l, c := newLog(t)
	from := func() string { t.Helper(); return l.following(t)["alice"].Inner }
	if _, err := l.Snapshot(t.Context(), "alice", 1); err != nil {
		t.Fatal(err)
	}
	if l.InnerBegun("alice") || from() != "" {
		t.Error("begun by itself")
	}
	if err := l.BeginInner(t.Context(), "alice"); err != nil {
		t.Fatal(err)
	}
	first := from()
	c.add(time.Hour)
	if err := l.BeginInner(t.Context(), "alice"); err != nil || first == "" || from() != first {
		t.Errorf("from %q, then %q, %v", first, from(), err)
	}
	again, err := Open(t.Context(), l.db, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if !again.InnerBegun("alice") || again.InnerBegun("bob") {
		t.Error("the next run doesn't know who has begun")
	}
}

// The events of inner rows expire no cursor of the chat before all are too many,
// and pruning leaves no gap.
func TestPruneInner(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ most, all int }{{2, 100}, {100, 4}, {1, 100}} {
		l, _ := newLog(t)
		l.most, l.all = tt.most, tt.all
		add := func(messages, calls int) {
			for i := range messages {
				l.mustInsert(t, "alice", answer(strings.Repeat("x", i+1)))
			}
			for range calls {
				l.mustInner(t, "alice", call(""), Inner{Tool: &InnerTool{Name: "Bash"}})
			}
		}
		add(1, 1)
		add(1, 3)
		add(1, 2) // each message has an event of its own, and so has each unread
		var before, after int
		count := func(n *int) {
			if err := l.db.Read().QueryRowContext(t.Context(), "SELECT COUNT(*) FROM app_events").Scan(n); err != nil {
				t.Fatal(err)
			}
		}
		count(&before)
		if err := l.PruneEvents(t.Context()); err != nil {
			t.Fatal(err)
		}
		count(&after)
		var talk, first, last int
		if err := l.db.Read().QueryRowContext(t.Context(), "SELECT COUNT(*) FILTER (WHERE type <> 'inner'), MIN(seq), MAX(seq) FROM app_events").Scan(&talk, &first, &last); err != nil {
			t.Fatal(err)
		}
		if talk > tt.most || after > tt.all || last-first+1 != after {
			t.Errorf("most %d, all %d: %d events of %d, %d of the chat, %d to %d", tt.most, tt.all, after, before, talk, first, last)
		}
	}
}

// The down migration leaves an older version nothing it would show in the chat.
func TestInnerDown(t *testing.T) {
	t.Parallel()
	l, _ := newLog(t)
	l.mustSend(t, "alice", 1)
	l.mustInner(t, "alice", call("x"), Inner{Tool: &InnerTool{Name: "Bash"}})
	down, err := fs.Glob(migrations.Main(), "*_app_inner.down.sql")
	if err != nil || len(down) != 1 {
		t.Fatalf("%v, %v", down, err)
	}
	query, err := fs.ReadFile(migrations.Main(), down[0])
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.db.Write().ExecContext(t.Context(), string(query)); err != nil {
		t.Fatal(err)
	}
	var rows, events int
	err = l.db.Read().QueryRowContext(t.Context(), `SELECT (SELECT COUNT(*) FROM app_messages),
		(SELECT COUNT(*) FROM app_events WHERE type = 'inner')`).Scan(&rows, &events)
	if err != nil || rows != 1 || events != 0 {
		t.Errorf("%d rows, %d inner events, %v", rows, events, err)
	}
}
