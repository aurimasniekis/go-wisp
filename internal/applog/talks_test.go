package applog

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func (l *Log) mustStill(t *testing.T) Still {
	t.Helper()
	s, err := l.Still(t.Context(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// A message that comes as its talk ends is in one talk: in the one that then goes
// on, or in a new one. A thousand times, over five logs.
func TestMessageAsATalkEnds(t *testing.T) {
	t.Parallel()
	var ended, kept atomic.Int64
	t.Run("logs", func(t *testing.T) {
		for n := range 5 {
			t.Run(fmt.Sprint(n), func(t *testing.T) {
				t.Parallel()
				messagesAsTalksEnd(t, &ended, &kept)
			})
		}
	})
	if ended.Load() == 0 || kept.Load() == 0 {
		t.Errorf("%d ended first and %d messages came first: want some of both", ended.Load(), kept.Load())
	}
}

func messagesAsTalksEnd(t *testing.T, ended, kept *atomic.Int64) {
	l, c := newLog(t)
	l.topicsOn(t)
	// As Accept stores a message, on its connection, but finished.
	say := func() (row Row, err error) {
		err = l.write(t.Context(), l.accept, "applog.accept", "alice", func(tx *Tx) error {
			row, err = tx.insertSaid(Row{Chat: QuickChat, From: FromOperator, Text: "hello", Format: "plain", State: StateDone})
			return err
		})
		return row, err
	}
	row, err := say()
	if err != nil {
		t.Fatal(err)
	}
	for i := range 200 {
		talk := row.Talk
		c.add(31 * time.Minute)
		var wg sync.WaitGroup
		var end, sent error
		start := make(chan struct{})
		// Each has a head start in half of them.
		wg.Go(func() {
			<-start
			time.Sleep(time.Duration(i%2*50) * time.Microsecond)
			end = l.EndQuiet(t.Context(), "alice", talk, 30*time.Minute)
		})
		wg.Go(func() {
			<-start
			time.Sleep(time.Duration((i+1)%2*50) * time.Microsecond)
			row, sent = say()
		})
		close(start)
		wg.Wait()
		switch {
		case sent != nil:
			t.Fatal(sent)
		case end == nil && row.Talk != talk && row.Talk == row.ID:
			ended.Add(1)
		case errors.Is(end, ErrTalkState) && row.Talk == talk:
			kept.Add(1)
		default:
			t.Fatalf("message %d is in talk %d of %d, whose end gave %v", row.ID, row.Talk, talk, end)
		}
	}
}

// mustSaid stores a finished message and returns its id.
func (l *Log) mustSaid(t *testing.T, client int64) int64 {
	t.Helper()
	a, _, err := l.Accept(t.Context(), "alice", Send{ClientID: client, Chat: QuickChat, Text: "hello", Format: "plain"})
	if err != nil {
		t.Fatal(err)
	}
	l.mustWrite(t, "alice", func(tx *Tx) error { return tx.Change(a.ID, func(r *Row) { r.State = StateDone }) })
	return a.ID
}

// How still a talk is goes by when its messages were stored, of either side; a
// clock that was ahead makes none of them younger than what came after it.
func TestStill(t *testing.T) {
	t.Parallel()
	l, c := newLog(t)
	if _, err := l.Still(t.Context(), "alice"); !errors.Is(err, ErrNoRow) {
		t.Fatalf("without a talk: %v", err)
	}
	l.topicsOn(t)
	talk := l.said(t, "hello")
	c.add(10 * time.Minute)
	l.inTalk(t, talk, "hi")
	c.add(5 * time.Minute)
	if s := l.mustStill(t); s != (Still{Talk: talk, Quiet: 5 * time.Minute, Own: 15 * time.Minute}) {
		t.Errorf("%+v", s)
	}
	// Neither another channel, nor a topic, nor an inner row says anything in it.
	c.add(time.Minute)
	a := answer("on another channel")
	a.Via = "telegram"
	b := answer("in a topic")
	b.Chat = l.mustTopic(t, 1, "Kitchen").ID
	l.mustInsert(t, "alice", a, b)
	l.mustInner(t, "alice", Row{Chat: QuickChat, Talk: talk, Kind: KindTask, From: FromFront}, Inner{Task: &InnerTask{}})
	if s := l.mustStill(t); s.Quiet != 6*time.Minute || s.Own != 16*time.Minute {
		t.Errorf("%+v", s)
	}
	c.add(48 * time.Hour) // the clock is ahead
	l.said(t, "from the future")
	c.add(-48 * time.Hour)
	if s := l.mustStill(t); s.Quiet != 0 || s.Own != 0 {
		t.Errorf("stored ahead: %+v", s)
	}
	l.inTalk(t, talk, "again")
	c.add(7 * time.Minute)
	if s := l.mustStill(t); s.Quiet != 7*time.Minute || s.Own != 7*time.Minute {
		t.Errorf("as old as the next: %+v", s)
	}
	if _, _, err := l.Accept(t.Context(), "alice", Send{ClientID: 77, Chat: QuickChat, Text: "wait", Format: "plain"}); err != nil {
		t.Fatal(err)
	}
	c.add(time.Hour)
	if s := l.mustStill(t); !s.Waits {
		t.Errorf("a message waits: %+v", s)
	}
	if err := l.EndQuiet(t.Context(), "alice", talk, time.Minute); !errors.Is(err, ErrTalkState) {
		t.Errorf("ended with a message that waits: %v", err)
	}
}

// Each chat's oldest open message is there, whatever waits in the others.
func TestOpenOfEachChat(t *testing.T) {
	t.Parallel()
	l, _ := newLog(t)
	topic := l.mustTopic(t, 1, "Kitchen").ID
	send := func(client, chat int64) int64 {
		t.Helper()
		a, _, err := l.Accept(t.Context(), "alice", Send{ClientID: client, Chat: chat, Text: "hi", Format: "plain"})
		if err != nil {
			t.Fatal(err)
		}
		return a.ID
	}
	first, _, second := send(2, QuickChat), send(3, QuickChat), send(4, topic)
	send(5, topic)
	open, err := l.Open(t.Context(), "alice")
	if err != nil || len(open) != 2 || open[0].ID != first || open[1].ID != second {
		t.Fatalf("%+v, %v", open, err)
	}
}

// The inner rows of a deleted topic don't come back, nor does a delivery that was
// dropped.
func TestInnerRowsOfADeletedTopic(t *testing.T) {
	t.Parallel()
	c := newClock()
	path := filepath.Join(t.TempDir(), "wisp.db")
	l := openLog(t, path, c.now)
	topic := l.mustTopic(t, 1, "Kitchen").ID
	for _, kind := range []string{KindTask, KindToolCall, KindBrainReply} {
		l.mustInner(t, "alice", Row{Chat: topic, Kind: kind, From: FromBrain, Ref: "i-1"}, Inner{})
	}
	l.mustWrite(t, "alice", func(tx *Tx) error { return tx.Drop("turn-1", 2) })
	l.mustDelete(t, topic)
	if _, err := l.Purge(t.Context()); err != nil {
		t.Fatal(err)
	}
	l = openLog(t, path, c.now) // a restart
	l.mustWrite(t, "alice", func(tx *Tx) error {
		for _, kind := range []string{KindTask, KindToolCall, KindBrainReply} {
			if id, err := tx.InnerByRef(kind, "i-1"); err != nil || id != 0 {
				t.Errorf("%s: %d, %v", kind, id, err)
			}
		}
		if _, err := tx.InnerByRef(KindTask, "i-2"); !errors.Is(err, ErrNoRow) {
			t.Errorf("another: %v", err)
		}
		return nil
	})
	if has, err := l.HasDelivery(t.Context(), "alice", "turn-1", 2); err != nil || !has {
		t.Errorf("the dropped delivery: %v, %v", has, err)
	}
}

// What was said before a message: in its topic, in its talk, or in the talk
// before.
func TestBefore(t *testing.T) {
	t.Parallel()
	l, c := newLog(t)
	l.topicsOn(t)
	before := func(id int64) (Told, *Told) {
		t.Helper()
		told, earlier, err := l.Before(context.Background(), "alice", l.mustRow(t, id), 3, 24*time.Hour, 2)
		if err != nil {
			t.Fatal(err)
		}
		return told, earlier
	}
	texts := func(rows []Row) (out []string) {
		for _, r := range rows {
			out = append(out, r.Text)
		}
		return out
	}
	talk := l.said(t, "one")
	for _, text := range []string{"two", "three", "four"} {
		l.inTalk(t, talk, text)
	}
	l.mustWrite(t, "alice", func(tx *Tx) error {
		return tx.SetJob("j-1", Job{Source: "ios_client", Chat: QuickChat, Row: 1, Talk: talk})
	})
	last := l.mustSaid(t, 1)
	if told, earlier := before(last); earlier != nil || !slices.Equal(texts(told.Rows), []string{"two", "three", "four"}) || !slices.Equal(told.Jobs, []string{"j-1"}) {
		t.Errorf("in the talk: %+v, %+v", told, earlier)
	}
	topic := l.sorted(t, talk, true)
	c.add(time.Hour)
	next := l.mustSaid(t, 2)
	if told, earlier := before(next); len(told.Rows) != 0 || earlier == nil || earlier.Title == "" || !slices.Equal(texts(earlier.Rows), []string{"four", "hello"}) {
		t.Errorf("a new talk: %+v, %+v", told, earlier)
	}
	a, _, err := l.Accept(t.Context(), "alice", Send{ClientID: 3, Chat: topic, Text: "and now?", Format: "plain"})
	if err != nil {
		t.Fatal(err)
	}
	if told, earlier := before(a.ID); earlier != nil || told.Title == "" || !slices.Equal(texts(told.Rows), []string{"three", "four", "hello"}) || !slices.Equal(told.Jobs, []string{"j-1"}) {
		t.Errorf("in the topic: %+v, %+v", told, earlier)
	}
	l.sorted(t, next, true)
	c.add(25 * time.Hour)
	if _, earlier := before(l.mustSaid(t, 4)); earlier != nil {
		t.Errorf("a day later: %+v", earlier)
	}
}

// The places of an answer are the Quick Chat and, once its talk is sorted, its
// topic; a deleted one has none.
func TestPlaces(t *testing.T) {
	t.Parallel()
	l, _ := newLog(t)
	l.topicsOn(t)
	places := func(want ...int64) {
		t.Helper()
		if got, err := l.Places(t.Context(), "alice", "n-1"); err != nil || !slices.Equal(got, want) {
			t.Errorf("places %v, %v; want %v", got, err, want)
		}
	}
	places()
	talk := l.said(t, "hello")
	a := answer("May I?")
	a.Talk, a.Re = talk, "n-1"
	l.mustInsert(t, "alice", a)
	places(QuickChat)
	topic := l.sorted(t, talk, true)
	places(QuickChat, topic)
	l.mustDelete(t, topic)
	places()
}
