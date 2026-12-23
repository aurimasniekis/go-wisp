package applog

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"
)

func (l *Log) mustSnapshot(t *testing.T, operator string, n int) Snapshot {
	t.Helper()
	s, err := l.Snapshot(t.Context(), operator, n)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func ids(rows []Row) []int64 {
	out := []int64{}
	for _, r := range rows {
		out = append(out, r.ID)
	}
	return out
}

func TestSnapshotEmpty(t *testing.T) {
	t.Parallel()
	l, c := newLog(t)
	opened := c.now().UnixMilli()
	for range 2 {
		s := l.mustSnapshot(t, "alice", 50)
		if s.Cursor != Start || s.RemovedUpTo != 0 || len(s.Chats) != 1 || s.Chats[0].ID != QuickChat ||
			len(s.Chats[0].Rows) != 0 || s.Chats[0].HasMore || s.Chats[0].ReadState != (ReadState{}) {
			t.Errorf("snapshot %+v", s)
		}
		c.add(time.Hour)
	}
	var at int64
	if err := l.db.Read().QueryRowContext(t.Context(), `SELECT opened_at FROM app_operators WHERE operator = 'alice'`).
		Scan(&at); err != nil || at != opened {
		t.Errorf("opened_at %d, %v; want the first snapshot's %d", at, err, opened)
	}
}

// A write that lands while a snapshot is read is neither in it nor lost.
func TestSnapshotIsOfOneMoment(t *testing.T) {
	t.Parallel()
	l, _ := newLog(t)
	l.mustSend(t, "alice", 1)
	l.afterCursor = func() {
		l.afterCursor = nil
		l.mustInsert(t, "alice", answer("in between"))
	}
	s := l.mustSnapshot(t, "alice", 50)
	if got := ids(s.Chats[0].Rows); !slices.Equal(got, []int64{1}) || s.Chats[0].Unread != 0 {
		t.Errorf("rows %v, unread %d; want the snapshot's moment", got, s.Chats[0].Unread)
	}
	events := l.mustAfter(t, "alice", s.Cursor, 10).Events
	if len(events) != 2 || events[0].Message == nil || events[0].Message.ID != 2 || events[1].Read == nil {
		t.Errorf("after the cursor: %+v", events)
	}
}

func TestHistory(t *testing.T) {
	t.Parallel()
	l, _ := newLog(t)
	for i := range 5 {
		l.mustSend(t, "alice", int64(i))
	}
	l.mustSend(t, "bob", 1)
	s := l.mustSnapshot(t, "alice", 2)
	if got := ids(s.Chats[0].Rows); !slices.Equal(got, []int64{4, 5}) || !s.Chats[0].HasMore {
		t.Errorf("snapshot rows %v, more %v", got, s.Chats[0].HasMore)
	}
	for _, tt := range []struct {
		name   string
		before int64
		n      int
		want   []int64
		more   bool
	}{
		{"newest", 0, 2, []int64{4, 5}, true},
		{"a page back", 4, 2, []int64{2, 3}, true},
		{"the last page", 2, 2, []int64{1}, false},
		{"exactly what is left", 3, 2, []int64{1, 2}, false},
		{"past the beginning", 1, 2, []int64{}, false},
		{"past the newest", 100, 10, []int64{1, 2, 3, 4, 5}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rows, more, err := l.History(t.Context(), "alice", QuickChat, tt.before, tt.n)
			if err != nil || !slices.Equal(ids(rows), tt.want) || more != tt.more {
				t.Errorf("%v, more %v, %v; want %v, %v", ids(rows), more, err, tt.want, tt.more)
			}
		})
	}
	if rows, more, err := l.History(t.Context(), "carol", QuickChat, 0, 10); err != nil || len(rows) != 0 || more {
		t.Errorf("an empty log: %v %v %v", rows, more, err)
	}
	if _, _, err := l.History(t.Context(), "alice", 2, 0, 10); !errors.Is(err, ErrNoChat) {
		t.Errorf("another chat: %v", err)
	}
}

func (l *Log) mustRead(t *testing.T, operator string, upTo int64) Chat {
	t.Helper()
	c, err := l.MarkRead(t.Context(), operator, QuickChat, upTo)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestMarkRead(t *testing.T) {
	t.Parallel()
	l, _ := newLog(t)
	if c := l.mustRead(t, "alice", 7); c.ReadUpTo != 0 || c.Rev != 1 {
		t.Errorf("an empty chat: %+v", c)
	}
	grouped := func(i int) Row {
		r := answer("chart")
		r.Group = Group{Key: "k", Index: i, Size: 2}
		return r
	}
	l.mustInsert(t, "alice", answer("one"), grouped(0), grouped(1), answer("two"))
	// 0 is accepted and changes nothing.
	before := l.mustRead(t, "alice", 0)
	if before.ReadUpTo != 0 || before.Unread != 3 {
		t.Errorf("up to 0: %+v", before)
	}
	// A group counts once, also when the marker falls inside it.
	in := l.mustRead(t, "alice", 2)
	if in.ReadUpTo != 2 || in.Unread != 2 || in.Rev != before.Rev+1 {
		t.Errorf("inside the group: %+v, before %+v", in, before)
	}
	cursor, err := l.Cursor(t.Context(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	for _, upTo := range []int64{2, 1, 0} {
		if c := l.mustRead(t, "alice", upTo); c != in {
			t.Errorf("up to %d moved it: %+v", upTo, c)
		}
	}
	if p := l.mustAfter(t, "alice", cursor, 10); len(p.Events) != 0 {
		t.Errorf("events without a change: %+v", p.Events)
	}
	if c := l.mustRead(t, "alice", 1000); c.ReadUpTo != 4 || c.Unread != 0 {
		t.Errorf("past the newest: %+v", c)
	}
	p := l.mustAfter(t, "alice", cursor, 10)
	if len(p.Events) != 1 || p.Events[0].Read == nil || p.Events[0].Read.ReadUpTo != 4 {
		t.Errorf("events: %+v", p.Events)
	}
	if _, err := l.MarkRead(t.Context(), "alice", 2, 1); !errors.Is(err, ErrNoChat) {
		t.Errorf("another chat: %v", err)
	}
}

// Retention removes the rows the markers name, not the markers.
func TestMarkersStay(t *testing.T) {
	t.Parallel()
	l, _ := newLog(t)
	l.mustSend(t, "alice", 1)
	l.mustWrite(t, "alice", func(tx *Tx) error { return tx.Change(1, func(r *Row) { r.State = StateDone }) })
	l.mustInsert(t, "alice", answer("one"))
	l.mustRead(t, "alice", 2)
	l.mustWrite(t, "alice", func(tx *Tx) error { return remove(tx, 2) })
	s := l.mustSnapshot(t, "alice", 10)
	c := s.Chats[0]
	if s.RemovedUpTo != 2 || c.ReadUpTo != 2 || c.TakenUpTo != 1 || len(c.Rows) != 0 || c.HasMore {
		t.Errorf("snapshot %+v", s)
	}
	if got := l.mustRead(t, "alice", 100); got.ReadUpTo != 2 {
		t.Errorf("a marker without rows: %+v", got)
	}
}

func TestTakenUpTo(t *testing.T) {
	t.Parallel()
	l, _ := newLog(t)
	for i := range 3 {
		l.mustSend(t, "alice", int64(i))
	}
	state := func(id int64, s string) {
		t.Helper()
		l.mustWrite(t, "alice", func(tx *Tx) error { return tx.Change(id, func(r *Row) { r.State = s }) })
	}
	want := func(step string, id int64) {
		t.Helper()
		if got := l.mustSnapshot(t, "alice", 10).Chats[0].TakenUpTo; got != id {
			t.Errorf("%s: taken_up_to %d, want %d", step, got, id)
		}
	}
	want("all queued", 0)
	state(2, StateTaken)
	want("the first still queued", 0)
	state(1, StateFailed)
	want("failed counts", 2)
	// An assistant's row has no say, and doesn't become the marker.
	l.mustInsert(t, "alice", answer("one"))
	want("an answer", 2)
	// A row from another channel is passed over, never past a queued one.
	said := Row{Chat: QuickChat, From: FromOperator, Via: "telegram", Text: "there", Format: "plain", State: StateDone}
	l.mustInsert(t, "alice", said) // 5
	want("behind a queued row", 2)
	state(3, StateDone)
	want("nothing queued", 5)
	// A row that waits again, or comes late with a lower id, doesn't move it
	// back.
	state(1, StateQueued)
	l.mustSend(t, "alice", 9) // 6
	want("never back", 5)
	state(1, StateDone)
	want("still waiting for the newest", 5)
	state(6, StateDone)
	want("all done", 6)
}

func TestMarkReadThatMovesNothing(t *testing.T) {
	t.Parallel()
	l, _ := newLog(t)
	l.mustInsert(t, "alice", answer("one"), answer("two"))
	moved := l.mustRead(t, "alice", 2)
	woken := l.Changed("alice")
	// The write connection is taken: a read that went for it would time out.
	tx, err := l.db.Write().BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for _, upTo := range []int64{0, 1, 2, 100} {
		if c, err := l.MarkRead(ctx, "alice", QuickChat, upTo); err != nil || c != moved {
			t.Errorf("up to %d: %+v, %v; want %+v", upTo, c, err, moved)
		}
	}
	if _, err := l.MarkRead(ctx, "alice", 2, 1); !errors.Is(err, ErrNoChat) {
		t.Errorf("another chat: %v", err)
	}
	select {
	case <-woken:
		t.Error("the streams were woken")
	default:
	}
}

func TestMarkReadTwoDevices(t *testing.T) {
	t.Parallel()
	l, _ := newLog(t)
	const rows = 20
	for range rows {
		l.mustInsert(t, "alice", answer("row"))
	}
	start := l.mustRead(t, "alice", 0)
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			for upTo := int64(1); upTo <= rows; upTo++ {
				c, err := l.MarkRead(t.Context(), "alice", QuickChat, upTo)
				if err != nil || c.ReadUpTo < upTo || c.Unread != rows-int(c.ReadUpTo) {
					t.Errorf("up to %d: %+v, %v", upTo, c, err)
					return
				}
			}
		})
	}
	wg.Wait()
	// Each move is told once, whichever device made it.
	if c := l.mustRead(t, "alice", rows); c.ReadUpTo != rows || c.Rev != start.Rev+rows {
		t.Errorf("at the end: %+v, at the start %+v", c, start)
	}
}
