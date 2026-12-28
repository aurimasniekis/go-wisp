package iosapp

import (
	"context"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/attachment"
	"github.com/aurimasniekis/go-wisp/internal/brain"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/store/storetest"
	"github.com/aurimasniekis/go-wisp/internal/trace"
	"github.com/aurimasniekis/go-wisp/migrations"
)

// somebody is an assistant that only says whether it is there, and what its
// turn_timeout is.
type somebody struct {
	Assistants
	gone    bool
	timeout time.Duration
	asked   int // of TurnTimeout
	jobs    []brain.SessionView
	away    bool // its brain
}

func (s *somebody) Sessions(string) ([]brain.SessionView, bool) { return s.jobs, !s.away }

func (s *somebody) TurnTimeout(string) time.Duration { s.asked++; return s.timeout }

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

func track(t *testing.T) *tracked { t.Helper(); return trackAt(t, nil) }

// trackAt is track with a clock of the log's own.
func trackAt(t *testing.T, now func() time.Time) *tracked {
	t.Helper()
	db, err := store.Open(t.Context(), store.Options{Path: storetest.Path(t),
		Migrations: migrations.Main(), Extra: migrations.Go()})
	if err != nil {
		t.Fatal(err)
	}
	app, err := applog.Open(t.Context(), db, applog.Options{Now: now})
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
	if len(v.Open) == 0 {
		return nil
	}
	return &v.Open[0]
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

// A job's answer that makes no row ends its progress too.
func TestJobAnswerWithoutRow(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, target, text string
		spoken             bool
	}{
		{"an empty answer", front.SourceApp, "", false},
		{"a voice answer without words", front.SourceAppVoice, "[laughs]", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			k := track(t)
			p := working(k)
			k.emit(noteOf("t1", "n1"), turnEnd("t1", ""))
			k.emit(block("n1", front.KindSend, tc.target))
			k.open(ProgressNoteReceived)
			if err := k.g.Deliver(t.Context(), operator(), front.Delivery{Kind: front.KindSend, Target: tc.target, Re: "n1",
				Note: true, Job: "t1", N: 1, Text: tc.text, Spoken: tc.spoken}, "turn-1"); err != nil {
				t.Fatal(err)
			}
			k.over(p.ID, OutcomeNoMessage)
			rows, _, err := k.g.cfg.App.History(t.Context(), "me", applog.QuickChat, 0, 10)
			if err != nil || len(rows) != 0 {
				t.Fatalf("rows %+v, %v", rows, err)
			}
		})
	}
}

// An answer in two parts whose first makes no row: the progress stays, and the
// row of the second ends and names it. With no row from either it ends after
// the second.
func TestJobAnswerInTwoParts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, target, first, second string
		spoken                      bool
		rows                        int
		outcome                     string
	}{
		{"then a text", front.SourceApp, "", "Done.", false, 1, ""},
		{"a voice answer without words, then a text", front.SourceAppVoice, "[laughs]", "Done.", true, 1, ""},
		{"then nothing", front.SourceApp, "", "", false, 0, OutcomeNoMessage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			k := track(t)
			p := working(k)
			k.emit(noteOf("t1", "n1"), turnEnd("t1", ""))
			k.emit(block("n1", front.KindSend, tc.target), block("n1", front.KindSend, tc.target))
			deliver := func(n int, text string) {
				t.Helper()
				// Without a voice, a spoken one is stored as its text.
				d := delivery{Delivery: front.Delivery{Kind: front.KindSend, Target: tc.target, Re: "n1",
					Note: true, Job: "t1", N: n, Text: text, Spoken: tc.spoken}, turn: "turn-1"}
				if _, err := k.o.store(t.Context(), d, false); err != nil {
					t.Fatal(err)
				}
			}
			deliver(1, tc.first)
			if q := k.open(ProgressNoteReceived); q.ID != p.ID {
				t.Fatalf("progress %+v", q)
			}
			deliver(2, tc.second)
			k.over(p.ID, tc.outcome)
			rows, _, err := k.g.cfg.App.History(t.Context(), "me", applog.QuickChat, 0, 10)
			if err != nil || len(rows) != tc.rows || tc.rows == 1 && rows[0].Progress != p.ID {
				t.Fatalf("rows %+v, %v", rows, err)
			}
		})
	}
}

// Files that go out on their own are a delivery to come: a voice answer without
// words leaves the progress to their row.
func TestJobAnswerWithFilesByThemselves(t *testing.T) {
	t.Parallel()
	k := track(t)
	p := working(k)
	k.emit(noteOf("t1", "n1"), turnEnd("t1", ""))
	guard := trace.Item{Type: "runtime.guard", Data: map[string]any{"rule": "files go in writing", "re": "n1", "n": 2,
		"after": map[string]string{"kind": front.KindSend, "target": front.SourceApp}}}
	k.emit(block("n1", front.KindSend, front.SourceAppVoice), guard)
	for _, d := range []front.Delivery{
		{Target: front.SourceAppVoice, N: 1, Text: "[laughs]", Spoken: true},
		{Target: front.SourceApp, N: 2, Files: []attachment.Attachment{{ID: "f-1", Kind: "document", Name: "plan.txt"}}},
	} {
		k.open(ProgressNoteReceived)
		d.Kind, d.Re, d.Note, d.Job = front.KindSend, "n1", true, "t1"
		if _, err := k.o.store(t.Context(), delivery{Delivery: d, turn: "turn-1"}, false); err != nil {
			t.Fatal(err)
		}
	}
	k.over(p.ID, "")
	rows, _, err := k.g.cfg.App.History(t.Context(), "me", applog.QuickChat, 0, 10)
	if err != nil || len(rows) != 1 || rows[0].Progress != p.ID {
		t.Fatalf("rows %+v, %v", rows, err)
	}
}

// turn_timeout is asked of the assistants only once a job was silent for the
// job limit, a message open or not: it can wait for a setup change.
func TestTurnTimeoutAskedWhenSilent(t *testing.T) {
	t.Parallel()
	k := track(t)
	p := working(k)
	k.a.timeout = time.Hour
	k.open(ProgressWorking)
	if k.a.asked != 0 {
		t.Fatalf("asked %d times", k.a.asked)
	}
	k.send(1)
	k.g.cfg.JobLimit = time.Nanosecond
	k.open(ProgressWaiting)
	if k.a.asked != 1 {
		t.Fatalf("asked %d times", k.a.asked)
	}
	// The job wasn't ended: it is shown again.
	k.over(p.ID, OutcomeReplaced)
}

// The reply of a commit was lost: the rows are there and the note still is on
// its way. Delivering it again ends the progress.
func TestJobAnswerAlreadyThere(t *testing.T) {
	t.Parallel()
	k := track(t)
	p := working(k)
	k.emit(noteOf("t1", "n1"), turnEnd("t1", ""))
	k.open(ProgressNoteReceived)
	if err := k.g.cfg.App.Write(t.Context(), "me", func(tx *applog.Tx) error {
		_, err := tx.Insert(applog.Row{Chat: applog.QuickChat, From: applog.FromAssistant, Re: "n1", Turn: "turn-1", N: 1,
			Part: 1, Text: "News.", Format: "markdown", Progress: p.ID})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	k.open(ProgressNoteReceived)
	if err := k.g.Deliver(t.Context(), operator(), front.Delivery{Kind: front.KindSend, Target: front.SourceApp, Re: "n1",
		Note: true, Job: "t1", N: 1, Text: "News."}, "turn-1"); err != nil {
		t.Fatal(err)
	}
	k.over(p.ID, OutcomeNoMessage)
}

// A turn says nothing while a tool runs: with a long turn_timeout a job is
// waited for longer.
func TestJobLimitFollowsTurnTimeout(t *testing.T) {
	t.Parallel()
	k := track(t)
	p := working(k)
	k.g.cfg.JobLimit, k.a.timeout = time.Nanosecond, time.Hour
	if q := k.open(ProgressWorking); q.ID != p.ID {
		t.Fatalf("progress %+v", q)
	}
	k.a.timeout = 0
	k.over(p.ID, OutcomeFailed)
}

// A lower row completes a group, and was given before the progress looked: it
// is the same progress. Another send has its own.
func TestGroupKeepsProgress(t *testing.T) {
	t.Parallel()
	k := track(t)
	k.o.p.assistant(true)
	set := func(id int64, ref, group string, tries int) Progress {
		t.Helper()
		k.o.p.mu.Lock()
		defer k.o.p.mu.Unlock()
		row := applog.Row{ID: id, Chat: applog.QuickChat, Ref: ref, Tries: tries, Group: applog.Group{Key: group}}
		k.o.p.set(applog.QuickChat, look{rows: map[int64]openRow{applog.QuickChat: {Row: row}}})
		return k.o.p.open[applog.QuickChat].Progress
	}
	first := set(11, "b", "g1", 0)
	if p := set(10, "a", "g1", 1); p.ID != first.ID || p.Message != 10 {
		t.Fatalf("progress %+v, was %+v", p, first)
	}
	if p := set(10, "a", "g1", 1); p.ID != first.ID {
		t.Fatalf("progress %+v, was %+v", p, first)
	}
	second := set(12, "c", "g2", 1)
	third := set(13, "d", "", 0)
	if second.ID == first.ID || third.ID == second.ID {
		t.Fatalf("two sends share a progress: %s, %s, %s", first.ID, second.ID, third.ID)
	}
	if back := set(10, "a", "g1", 1); back.ID == first.ID {
		t.Fatal("an ended id is back")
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
