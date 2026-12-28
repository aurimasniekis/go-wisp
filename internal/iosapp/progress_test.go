package iosapp_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/brain"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/iosapp"
	"github.com/aurimasniekis/go-wisp/internal/setup"
)

// progress waits for an open progress in state.
func (w *wisp) progress(t *testing.T, state string) (p iosapp.Progress) {
	t.Helper()
	var last []iosapp.Progress
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		v, _ := w.gw.Progress("me")
		if len(v.Open) > 0 && v.Open[0].State == state {
			return v.Open[0]
		}
		last = v.Open
		if time.Now().After(end) {
			t.Fatalf("no progress %s, last %+v", state, last)
		}
	}
}

// ended waits for the end of a progress and returns its outcome; "" says that a
// row ended it.
func (w *wisp) ended(t *testing.T, id string) (outcome string) {
	t.Helper()
	waitFor(t, "end of the progress", func() bool {
		v, _ := w.gw.Progress("me")
		for _, e := range v.Ended {
			if e.ID == id {
				outcome = e.Outcome
				return true
			}
		}
		return false
	})
	return outcome
}

func (w *wisp) quiet(t *testing.T) {
	t.Helper()
	waitFor(t, "no progress", func() bool {
		v, _ := w.gw.Progress("me")
		return len(v.Open)+len(v.Ending) == 0
	})
}

// named are the progress ids of the rows that aren't the operator's.
func (w *wisp) named(t *testing.T) (out []string) {
	t.Helper()
	for _, r := range w.answersOf(t) {
		out = append(out, r.Progress)
	}
	return out
}

// gate holds a turn until let is called; held tells that one waits.
func gate() (before func(context.Context) error, held chan struct{}, let func()) {
	held = make(chan struct{}, 8)
	open := make(chan struct{}, 8)
	return func(ctx context.Context) error {
		held <- struct{}{}
		select {
		case <-open:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}, held, func() { open <- struct{}{} }
}

// Each message in turn has a progress, which the first row of its answer
// ends; one that says nothing ends without a row.
func TestProgressOfMessages(t *testing.T) {
	t.Parallel()
	before, held, let := gate()
	w := run(t, seeded(t), &model{before: before, say: func(id, text string) string {
		if text == "thanks" {
			return fmt.Sprintf(`<none re=%q why="thanks"/>`, id)
		}
		return fmt.Sprintf(`<reply to="ios_client" re=%[1]q>One.</reply><send to="ios_client" re=%[1]q>Two.</send>`, id)
	}}, options{})
	first := w.send(t, 1, "hello", 0)
	<-held
	one := w.progress(t, iosapp.ProgressThinking)
	if one.Message != first.ID || !one.Holds || one.Chat != applog.QuickChat {
		t.Fatalf("progress %+v", one)
	}
	second := w.send(t, 2, "thanks", 0)
	if p := w.progress(t, iosapp.ProgressThinking); p.ID != one.ID {
		t.Fatalf("the second message took its place: %+v", p)
	}
	let()
	<-held
	if outcome := w.ended(t, one.ID); outcome != "" {
		t.Errorf("ended %q", outcome)
	}
	two := w.progress(t, iosapp.ProgressThinking)
	if two.ID == one.ID || two.Message != second.ID {
		t.Fatalf("progress %+v", two)
	}
	let()
	if outcome := w.ended(t, two.ID); outcome != iosapp.OutcomeNoMessage {
		t.Errorf("ended %q", outcome)
	}
	w.quiet(t)
	if got := w.named(t); !slices.Equal(got, []string{one.ID, ""}) {
		t.Errorf("rows name %q", got)
	}
}

// A turn that fails answers with the Front's line, which ends the progress.
func TestProgressOfAFailedTurn(t *testing.T) {
	t.Parallel()
	before, held, let := gate()
	w := run(t, seeded(t), &model{say: echo, before: func(ctx context.Context) error {
		if err := before(ctx); err != nil {
			return err
		}
		return errors.New("the model died")
	}}, options{})
	w.send(t, 1, "hello", 0)
	<-held
	p := w.progress(t, iosapp.ProgressThinking)
	let()
	<-held // once more on a fresh session
	let()
	if outcome := w.ended(t, p.ID); outcome != "" {
		t.Errorf("ended %q", outcome)
	}
	w.settled(t)
	w.quiet(t)
	if got := w.named(t); !slices.Equal(got, []string{p.ID}) {
		t.Errorf("rows name %q", got)
	}
}

// A stop ends all progress without a word; what goes on has a new id.
func TestProgressOverAStop(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	before, held, _ := gate()
	w := run(t, db, &model{say: echo, before: before}, options{})
	w.send(t, 1, "hello", 0)
	<-held
	old := w.progress(t, iosapp.ProgressThinking)
	w.stop(t)

	before, held, let := gate()
	w = run(t, db, &model{say: echo, before: before}, options{})
	<-held
	p := w.progress(t, iosapp.ProgressThinking)
	if p.ID == old.ID {
		t.Fatal("the id of before the stop is back")
	}
	let()
	w.settled(t)
	w.quiet(t)
	if got := w.named(t); !slices.Equal(got, []string{p.ID}) {
		t.Errorf("rows name %q", got)
	}
}

// A voice message is transcribed with a progress, and when there are no words
// the line that says so ends it.
func TestProgressOfAVoiceMessage(t *testing.T) {
	t.Parallel()
	h, f := speechFor(t)
	hold := make(chan struct{})
	f.set(func() { f.heard = "" })
	w := run(t, seeded(t), &model{say: echo}, options{speech: h})
	iosapp.HookDecode(w.gw, func() { <-hold })
	sent := w.sendVoice(t, "me", 1)
	p := w.progress(t, iosapp.ProgressTranscribing)
	if !p.Holds || p.Message != sent.ID {
		t.Fatalf("progress %+v", p)
	}
	close(hold)
	if outcome := w.ended(t, p.ID); outcome != "" {
		t.Errorf("ended %q", outcome)
	}
	w.quiet(t)
	if got := w.named(t); !slices.Equal(got, []string{p.ID}) {
		t.Errorf("rows name %q", got)
	}
}

// A message that starts a job: the Front's answer ends the message's progress,
// then the job has one, until its news names it.
func TestProgressOfAJob(t *testing.T) {
	t.Parallel()
	turn := make(chan struct{})
	jobs := &jobBrain{fn: func(_ int, _ string, call callTool) {
		<-turn
		tell(call, "News.")
	}}
	m := passing()
	m.say = func(id, _ string) string {
		return fmt.Sprintf(`<reply to="ios_client" re=%[1]q>On it.</reply><task re=%[1]q>Do it.</task>`, id)
	}
	w := run(t, seeded(t), m, options{brain: jobs})
	sent := w.send(t, 1, "new job", 0)
	p := w.progress(t, iosapp.ProgressWorking)
	if p.Holds || p.Message != sent.ID {
		t.Fatalf("progress %+v", p)
	}
	w.settled(t)
	close(turn)
	if outcome := w.ended(t, p.ID); outcome != "" {
		t.Errorf("ended %q", outcome)
	}
	w.quiet(t)
	got := w.named(t)
	if len(got) != 2 || got[1] != p.ID || got[0] == p.ID {
		t.Errorf("rows name %q, the job's progress is %q", got, p.ID)
	}
}

// failing is a brain whose turns fail once let.
type failing struct{ let chan struct{} }

func (f failing) Start(context.Context, brain.StartSpec) (brain.Conversation, error) { return f, nil }

func (f failing) Turn(ctx context.Context, _ string, _ func(brain.ToolCall)) (brain.TurnResult, error) {
	select {
	case <-f.let:
	case <-ctx.Done():
		return brain.TurnResult{}, ctx.Err()
	}
	return brain.TurnResult{}, errors.New("the brain died")
}

func (failing) Close() error { return nil }

// A job that fails is tried again at once, with the same progress; when that
// fails too, the line that says so ends it.
func TestProgressOfAFailedJob(t *testing.T) {
	t.Parallel()
	b := failing{let: make(chan struct{})}
	m := passing()
	w := run(t, seeded(t), m, options{brain: b})
	w.send(t, 1, "new job", 0)
	w.settled(t)
	p := w.progress(t, iosapp.ProgressWorking)
	b.let <- struct{}{}
	// The advisor's try and then the rescue turn.
	go func() {
		for {
			select {
			case b.let <- struct{}{}:
			case <-t.Context().Done():
				return
			}
		}
	}()
	if outcome := w.ended(t, p.ID); outcome != "" {
		t.Errorf("ended %q", outcome)
	}
	w.quiet(t)
	rows := w.answersOf(t)
	if len(rows) != 1 || rows[0].Progress != p.ID || !strings.Contains(rows[0].Text, "without a result") {
		t.Errorf("rows %+v", rows)
	}
}

// held is a job brain whose turns begin only once let; a cut ends one that
// waits.
type held struct {
	*jobBrain
	turning, let chan struct{}
}

func (h held) Start(ctx context.Context, spec brain.StartSpec) (brain.Conversation, error) {
	c, err := h.jobBrain.Start(ctx, spec)
	if err != nil || spec.Servers["brain"] == nil {
		return c, err
	}
	return heldJob{c, h}, nil
}

type heldJob struct {
	brain.Conversation
	h held
}

func (j heldJob) Turn(ctx context.Context, env string, ended func(brain.ToolCall)) (brain.TurnResult, error) {
	j.h.turning <- struct{}{}
	select {
	case <-j.h.let:
		return j.Conversation.Turn(ctx, env, ended)
	case <-ctx.Done():
		return brain.TurnResult{}, ctx.Err()
	}
}

// A setup change cuts a job's running turn. With the app's source kept the job
// keeps its progress; without it the progress fails, and the job has a new one
// once the source is back.
func TestProgressOverASetupChange(t *testing.T) {
	t.Parallel()
	for _, removed := range []bool{false, true} {
		t.Run(fmt.Sprintf("source removed %t", removed), func(t *testing.T) {
			t.Parallel()
			db := seeded(t)
			with, err := setup.Load(t.Context(), db)
			if err != nil {
				t.Fatal(err)
			}
			with.Operators[0].CallAs = "Sam"
			with.Brain.TurnTimeout = time.Hour
			without := with
			without.Catalog.Sources = slices.DeleteFunc(slices.Clone(with.Catalog.Sources),
				func(s front.Source) bool { return s.Channel == front.ChannelApp })
			b := held{tells("News."), make(chan struct{}, 16), make(chan struct{})}
			w := run(t, db, passing(), options{brain: b})
			change := func(d setup.Data) {
				t.Helper()
				if err := setup.Save(t.Context(), setup.NewStores(db), d, "test"); err != nil {
					t.Fatal(err)
				}
				w.lm.Changed(t.Context())
			}
			w.send(t, 1, "new job", 0)
			<-b.turning
			w.settled(t)
			p := w.progress(t, iosapp.ProgressWorking)
			if removed {
				change(without)
				if outcome := w.ended(t, p.ID); outcome != iosapp.OutcomeFailed {
					t.Errorf("ended %q", outcome)
				}
				change(with)
			} else {
				change(with)
			}
			<-b.turning // the cut turn again
			if got := w.lm.TurnTimeout("me"); got != time.Hour {
				t.Errorf("turn_timeout %s", got)
			}
			q := w.progress(t, iosapp.ProgressWorking)
			if (q.ID == p.ID) == removed {
				t.Fatalf("progress %+v, was %+v", q, p)
			}
			close(b.let)
			if outcome := w.ended(t, q.ID); outcome != "" {
				t.Errorf("ended %q", outcome)
			}
			w.quiet(t)
			if got := w.named(t); !slices.Equal(got, []string{q.ID}) {
				t.Errorf("rows name %q, want %q", got, q.ID)
			}
		})
	}
}

// Rows from other channels open no progress, don't end or change the one of a
// message of the app, and name none.
func TestProgressAndOtherChannels(t *testing.T) {
	t.Parallel()
	before, held, let := gate()
	db := seeded(t)
	w := run(t, db, &model{before: before, say: echo}, options{})
	w.opened(t)
	tap := w.gw.Items(w.items)
	at := time.Now()
	// It has its answer, or the assistant's start would give it to the Front.
	tap.Emit(said(at, "telegram_chat", "tg-1", "hello"))
	tap.Emit(block(at, "telegram_chat", "t1", "tg-1", "Hi."))
	waitFor(t, "their rows", func() bool { return len(w.rows(t)) == 2 })
	w.quiet(t)

	sent := w.send(t, 1, "mine", 0)
	<-held
	p := w.progress(t, iosapp.ProgressThinking)
	ref := ""
	for _, r := range w.rows(t) {
		if r.ID == sent.ID {
			ref = r.Ref
		}
	}
	tap.Emit(block(at, "telegram_chat", "t2", ref, "Sent there, as you asked."))
	tap.Emit(item(at, "gateway.untaken", "web_chat", "", object{"id": "w-1", "text": "lost", "at": at, "line": "Not now."}))
	waitFor(t, "their rows", func() bool { return len(w.rows(t)) == 6 })
	time.Sleep(100 * time.Millisecond)
	if q := w.progress(t, iosapp.ProgressThinking); q != p {
		t.Errorf("progress %+v, was %+v", q, p)
	}
	let()
	if outcome := w.ended(t, p.ID); outcome != "" {
		t.Errorf("ended %q", outcome)
	}
	w.quiet(t)
	for _, r := range w.rows(t) {
		want := ""
		if r.From == applog.FromAssistant && r.Via == "" {
			want = p.ID
		}
		if r.Progress != want {
			t.Errorf("row %+v names %q, want %q", r, r.Progress, want)
		}
	}
}
