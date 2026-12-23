package iosapp

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/brain"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/trace"
	"github.com/aurimasniekis/go-wisp/migrations"
)

// somebody is an assistant that only says whether it is there.
type somebody struct {
	Assistants
	gone bool
}

func (s *somebody) Has(string) bool { return !s.gone }

func (s *somebody) Source(_, source string) (front.Source, bool) {
	return front.Source{Channel: front.ChannelApp}, source == front.SourceApp
}

func (s *somebody) Emit(trace.Item) {}

// tracked is the progress of one operator, worked out by hand: nothing runs.
type tracked struct {
	t *testing.T
	g *Gateway
	o *dispatcher
	a *somebody
}

func track(t *testing.T) *tracked {
	t.Helper()
	db, err := store.Open(t.Context(), store.Options{Path: filepath.Join(t.TempDir(), "wisp.db"),
		Migrations: migrations.Main(), Extra: migrations.Go()})
	if err != nil {
		t.Fatal(err)
	}
	app, err := applog.Open(t.Context(), db, applog.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Close(); _ = db.Close() })
	g := New(Config{DB: db, App: app})
	o := g.dispatcher("me")
	a := &somebody{}
	o.a = a
	return &tracked{t, g, o, a}
}

// job gives the job a home in the app.
func (k *tracked) job(thread string) {
	k.t.Helper()
	if err := k.g.cfg.App.Write(k.t.Context(), "me", func(tx *applog.Tx) error {
		return tx.SetJob(thread, applog.Job{Source: front.SourceApp, Row: 7, Chat: applog.QuickChat})
	}); err != nil {
		k.t.Fatal(err)
	}
}

func (k *tracked) send(client int64) applog.Accepted {
	k.t.Helper()
	a, _, err := k.g.cfg.App.Accept(k.t.Context(), "me", applog.Send{ClientID: client, Chat: applog.QuickChat,
		Written: time.Now(), Text: "hello", Format: "plain"})
	if err != nil {
		k.t.Fatal(err)
	}
	k.o.p.assistant(true)
	return a
}

// done ends the message without a row.
func (k *tracked) done(id int64) {
	k.t.Helper()
	if err := k.g.cfg.App.Write(k.t.Context(), "me", func(tx *applog.Tx) error {
		return tx.Change(id, func(r *applog.Row) { r.State = applog.StateDone })
	}); err != nil {
		k.t.Fatal(err)
	}
}

func (k *tracked) emit(items ...trace.Item) {
	for i := range items {
		items[i].Trace = "me"
	}
	k.g.saw(items...)
}

// now works out the progress and returns the open one.
func (k *tracked) now() *Progress {
	k.t.Helper()
	if _, err := k.o.p.reconcile(context.Background()); err != nil {
		k.t.Fatal(err)
	}
	v, _ := k.g.Progress("me")
	return v.Open
}

func (k *tracked) open(state string) Progress {
	k.t.Helper()
	p := k.now()
	if p == nil || p.State != state {
		k.t.Fatalf("progress %+v, want %s", p, state)
	}
	return *p
}

// over wants the progress id to have ended with outcome.
func (k *tracked) over(id, outcome string) {
	k.t.Helper()
	if p := k.now(); p != nil && p.ID == id {
		k.t.Fatalf("%s is still open: %+v", id, p)
	}
	v, _ := k.g.Progress("me")
	for _, e := range v.Ended {
		if e.ID == id {
			if e.Outcome != outcome || e.State != ProgressEnded || e.Holds {
				k.t.Fatalf("ended %+v, want outcome %q", e, outcome)
			}
			return
		}
	}
	k.t.Fatalf("%s didn't end: %+v", id, v.Ended)
}

func wakeOf(thread, id string) trace.Item {
	return trace.Item{Type: "brain.wake", Thread: thread, Data: brain.Wake{ID: id}}
}

func turnOf(thread string, wakes ...string) trace.Item {
	return trace.Item{Type: "brain.turn", Thread: thread, Data: map[string]any{"wakes": wakes}}
}

func turnEnd(thread, err string) trace.Item {
	return trace.Item{Type: "brain.turn_end", Thread: thread, Data: map[string]any{"error": err}}
}

func turnFailed(thread string, retry bool) trace.Item {
	return trace.Item{Type: "brain.turn_failed", Thread: thread, Data: map[string]any{"retry": retry}}
}

func dropped(thread, why string, wakes ...string) trace.Item {
	return trace.Item{Type: "brain.dropped", Thread: thread, Data: map[string]any{"wakes": wakes, "why": why}}
}

func noteOf(thread, id string) trace.Item {
	return trace.Item{Type: "brain.note", Thread: thread, Data: front.Note{ID: id, Thread: thread}}
}

func block(re, kind, target string) trace.Item {
	return trace.Item{Type: "front.block", Data: map[string]any{"re": re, "kind": kind, "target": target}}
}

// working is a job at work, with its progress.
func working(k *tracked) Progress {
	k.t.Helper()
	k.job("t1")
	k.emit(wakeOf("t1", "w1"))
	first := k.open(ProgressHandedOver)
	if first.Holds || first.Message != 7 || first.Chat != applog.QuickChat {
		k.t.Fatalf("progress %+v", first)
	}
	k.emit(turnOf("t1", "w1"))
	p := k.open(ProgressWorking)
	if p.ID != first.ID || !p.Since.Equal(first.Since) {
		k.t.Fatalf("another progress %+v, was %+v", p, first)
	}
	return p
}

// TestJobProgressEnds: each way a job's progress ends, and that its id doesn't
// come back.
func TestJobProgressEnds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		end     func(k *tracked)
		outcome string
	}{
		{"a turn with nothing to say", func(k *tracked) { k.emit(turnEnd("t1", "")) }, OutcomeNoMessage},
		{"a failed turn", func(k *tracked) { k.emit(turnEnd("t1", "boom")); k.emit(turnFailed("t1", false)) }, OutcomeFailed},
		{"dropped for a session that had ended", func(k *tracked) {
			k.emit(wakeOf("t1", "w2"), turnEnd("t1", ""))
			k.emit(dropped("t1", brain.DroppedEnded, "w2"))
		}, OutcomeNoMessage},
		{"refused after too many", func(k *tracked) {
			k.emit(wakeOf("t1", "w2"), turnEnd("t1", ""))
			k.emit(dropped("t1", "too many waited for a start", "w2"))
		}, OutcomeFailed},
		{"a note that gets no words", func(k *tracked) {
			k.emit(noteOf("t1", "n1"), turnEnd("t1", ""))
			k.emit(block("n1", front.KindNone, ""))
		}, OutcomeNoMessage},
		{"a note told elsewhere", func(k *tracked) {
			k.emit(noteOf("t1", "n1"), turnEnd("t1", ""))
			k.emit(block("n1", front.KindSend, "telegram_chat"), block("n1", front.KindTask, ""))
		}, OutcomeNoMessage},
		{"a note that becomes a call", func(k *tracked) {
			k.emit(noteOf("t1", "n1"), turnEnd("t1", ""))
			k.emit(block("n1", front.KindCall, "phone"))
		}, OutcomeNoMessage},
		{"a withdrawn note", func(k *tracked) {
			k.emit(noteOf("t1", "n1"))
			k.open(ProgressNoteReceived)
			k.emit(trace.Item{Type: "brain.advice", Thread: "t1", Data: map[string]any{"withdrawn": []string{"n1"}}}, turnEnd("t1", ""))
		}, OutcomeNoMessage},
		{"a note no turn puts into words", func(k *tracked) {
			k.emit(noteOf("t1", "n1"), turnEnd("t1", ""))
			k.open(ProgressNoteReceived)
			k.g.cfg.NoteLimit = time.Nanosecond
		}, OutcomeFailed},
		{"nothing more is heard", func(k *tracked) { k.g.cfg.JobLimit = time.Nanosecond }, OutcomeFailed},
		{"moved to another channel", func(k *tracked) {
			if err := k.g.Assign(k.t.Context(), "me", front.Task{Source: "telegram_chat", Thread: "t1", Re: "tg-1"}); err != nil {
				k.t.Fatal(err)
			}
		}, OutcomeReplaced},
		{"the assistant is removed", func(k *tracked) { k.a.gone = true }, OutcomeFailed},
		{"a message takes its place", func(k *tracked) { k.send(1) }, OutcomeReplaced},
		{"another job takes its place", func(k *tracked) { k.job("t2"); k.emit(wakeOf("t2", "x1")) }, OutcomeReplaced},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			k := track(t)
			p := working(k)
			tc.end(k)
			k.over(p.ID, tc.outcome)
			// Whatever comes later has an id of its own.
			k.emit(wakeOf("t1", "later"))
			if q := k.now(); q != nil && q.ID == p.ID {
				t.Fatalf("the id is back: %+v", q)
			}
		})
	}
}

// A failed turn that is tried again at once goes on with its progress.
func TestJobRetried(t *testing.T) {
	t.Parallel()
	k := track(t)
	p := working(k)
	k.emit(turnEnd("t1", "boom"))
	if q := k.open(ProgressWorking); q.ID != p.ID {
		t.Fatalf("progress %+v", q)
	}
	k.emit(turnFailed("t1", true))
	if q := k.open(ProgressHandedOver); q.ID != p.ID {
		t.Fatalf("progress %+v", q)
	}
	k.emit(wakeOf("t1", "rescue"))
	k.emit(turnOf("t1", "rescue"), turnEnd("t1", ""))
	k.over(p.ID, OutcomeNoMessage)
}

// The job that changed last is shown; when its progress ends the other comes
// back with a new id. While a message of the app is open none is.
func TestJobsTakeTurns(t *testing.T) {
	t.Parallel()
	k := track(t)
	one := working(k)
	k.job("t2")
	k.emit(wakeOf("t2", "x1"))
	two := k.open(ProgressHandedOver)
	k.over(one.ID, OutcomeReplaced)
	k.emit(turnOf("t2", "x1"))
	k.emit(turnEnd("t2", ""))
	k.over(two.ID, OutcomeNoMessage)
	back := k.open(ProgressWorking)
	if back.ID == one.ID {
		t.Fatal("an ended id is back")
	}
	sent := k.send(1)
	message := k.open(ProgressWaiting)
	k.over(back.ID, OutcomeReplaced)
	k.done(sent.ID)
	k.over(message.ID, OutcomeNoMessage)
	k.open(ProgressWorking)
}

// A job asked elsewhere has no progress.
func TestJobAskedElsewhere(t *testing.T) {
	t.Parallel()
	k := track(t)
	k.emit(wakeOf("t9", "w1"), turnOf("t9", "w1"), noteOf("t9", "n1"))
	if p := k.now(); p != nil {
		t.Fatalf("progress %+v", p)
	}
}

func operator() persona.Operator { return persona.Operator{ID: "me"} }

// A delivery's first row names the progress it ends, and the rest follow
// without one. A job that goes on gets a new one.
func TestRowEndsProgress(t *testing.T) {
	t.Parallel()
	k := track(t)
	p := working(k)
	k.emit(noteOf("t1", "n1"))
	k.open(ProgressNoteReceived)
	deliver := func(n int) {
		t.Helper()
		if err := k.g.Deliver(t.Context(), operator(), front.Delivery{Kind: front.KindSend, Target: front.SourceApp, Re: "n1",
			Note: true, Job: "t1", N: n, Text: "News."}, "turn-1"); err != nil {
			t.Fatal(err)
		}
	}
	k.emit(block("n1", front.KindSend, front.SourceApp))
	k.open(ProgressNoteReceived) // until the row is there
	deliver(1)
	k.over(p.ID, "")
	next := k.open(ProgressWorking)
	deliver(2)
	if q := k.open(ProgressWorking); q.ID != next.ID {
		t.Fatalf("the second row ended %+v", q)
	}
	rows, _, err := k.g.cfg.App.History(t.Context(), "me", applog.QuickChat, 0, 10)
	if err != nil || len(rows) != 2 || rows[0].Progress != p.ID || rows[1].Progress != "" {
		t.Fatalf("rows %+v, %v", rows, err)
	}
}

// A message's progress: its states, what holds, and its end.
func TestMessageProgress(t *testing.T) {
	t.Parallel()
	k := track(t)
	sent := k.send(1)
	p := k.open(ProgressWaiting)
	if p.Holds || p.Message != sent.ID {
		t.Fatalf("progress %+v", p)
	}
	k.o.p.phase("app-1")
	if q := k.open(ProgressThinking); q.ID != p.ID || !q.Holds {
		t.Fatalf("progress %+v", q)
	}
	// A second message changes nothing.
	k.send(2)
	k.open(ProgressThinking)
	k.g.cfg.HoldLimit = time.Nanosecond
	if q := k.open(ProgressThinking); q.Holds {
		t.Fatalf("it still holds: %+v", q)
	}
	// A turn that was cut waits again.
	k.o.p.phase("")
	k.open(ProgressWaiting)
	k.o.p.assistant(false)
	k.over(p.ID, OutcomeDelayed)
	if q := k.now(); q != nil {
		t.Fatalf("progress without an assistant: %+v", q)
	}
	k.o.p.assistant(true)
	again := k.open(ProgressWaiting)
	if again.ID == p.ID {
		t.Fatal("an ended id is back")
	}
	k.done(sent.ID)
	k.over(again.ID, OutcomeNoMessage)
	if q := k.open(ProgressWaiting); q.ID == again.ID || q.Message == sent.ID {
		t.Fatalf("the next message has %+v", q)
	}
}
