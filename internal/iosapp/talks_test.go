package iosapp

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/aurimasniekis/go-wisp/internal/appfiles"
	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/brain"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/setup"
)

// talking is a tracked operator with a talk of one answered message and a job,
// on a clock of the test's.
type talking struct {
	*tracked
	at   time.Time
	talk int64
}

func talk(t *testing.T) *talking {
	t.Helper()
	k := &talking{at: time.Date(2030, 1, 2, 10, 0, 0, 0, time.UTC)}
	k.tracked = trackAt(t, func() time.Time { return k.at })
	d := setup.Default()
	d.Operators = []persona.Operator{{ID: "me", Name: "Sam Example"}}
	if _, err := setup.Seed(t.Context(), setup.NewStores(k.g.cfg.DB), d, "test"); err != nil {
		t.Fatal(err)
	}
	if err := k.g.cfg.App.BeginTalks(t.Context(), "me"); err != nil {
		t.Fatal(err)
	}
	k.o.settled.Store(true)
	a := k.send(1)
	k.done(a.ID)
	k.talk = k.running().Talk
	k.write(func(tx *applog.Tx) error {
		return tx.SetJob("j-1", applog.Job{Source: front.SourceApp, Row: a.ID, Chat: applog.QuickChat, Talk: k.talk})
	})
	k.a.jobs = []brain.SessionView{{Thread: "j-1", State: brain.StateDone}}
	return k
}

func (k *talking) write(fn func(*applog.Tx) error) {
	k.t.Helper()
	if err := k.g.cfg.App.Write(k.t.Context(), "me", fn); err != nil {
		k.t.Fatal(err)
	}
}

// running is the running talk; its Talk is 0 when none runs.
func (k *talking) running() applog.Still {
	k.t.Helper()
	s, err := k.g.cfg.App.Still(k.t.Context(), "me")
	if err != nil && !errors.Is(err, applog.ErrNoRow) {
		k.t.Fatal(err)
	}
	return s
}

// after moves the clock and looks once, and says whether the talk is over.
func (k *talking) after(d time.Duration) bool {
	k.t.Helper()
	k.at = k.at.Add(d)
	if err := k.o.endTalk(k.t.Context()); err != nil {
		k.t.Fatal(err)
	}
	return k.running().Talk != k.talk
}

// What holds a talk open, and what doesn't.
func TestWhatHoldsATalk(t *testing.T) {
	t.Parallel()
	session := func(change func(*brain.SessionView)) func(*talking) {
		return func(k *talking) { change(&k.a.jobs[0]) }
	}
	late := func(job, re string) func(*talking) {
		return func(k *talking) {
			k.o.waiting = append(k.o.waiting, delivery{Delivery: front.Delivery{Kind: front.KindSend, Re: re, Text: "Here.", Job: job}, turn: "t"})
		}
	}
	for _, tt := range []struct {
		name string
		do   func(k *talking)
		// holds says that the talk goes on, and long that it does after six hours too.
		holds, long bool
	}{
		{"nothing", func(*talking) {}, false, false},
		{"a message that is queued", func(k *talking) { k.send(2) }, true, true},
		{"a message that is taken", func(k *talking) {
			id := k.send(2).ID
			k.write(func(tx *applog.Tx) error { return tx.Change(id, func(r *applog.Row) { r.State = applog.StateTaken }) })
		}, true, true},
		{"an answer to a message that isn't stored", late("", "app-1"), true, false},
		{"an answer of its job that isn't stored", late("j-1", "n-1"), true, false},
		{"an answer of another job that isn't stored", late("j-2", "n-1"), false, false},
		{"a turn that runs", session(func(s *brain.SessionView) { s.State = brain.StateActive }), true, false},
		{"a turn that is queued", session(func(s *brain.SessionView) { s.State = brain.StateQueued }), true, false},
		{"something waits for the job", session(func(s *brain.SessionView) { s.Pending = []brain.Wake{{ID: "w"}} }), true, false},
		{"a turn that is tried again", session(func(s *brain.SessionView) { s.RetryAt = time.Now() }), true, false},
		{"an open question", session(func(s *brain.SessionView) { s.State, s.Question = brain.StateWaiting, &brain.Question{Note: "n-1"} }), true, false},
		{"a live worker", session(func(s *brain.SessionView) { s.Workers = []string{"w-1"} }), true, false},
		{"a note on its way", func(k *talking) { k.emit(noteOf("j-1", "n-1")) }, true, false},
		{"a note that was told", func(k *talking) {
			k.emit(noteOf("j-1", "n-1"))
			k.emit(block("n-1", front.KindNone, ""))
		}, false, false},
		{"the gaps of a stop", func(k *talking) { k.o.settled.Store(false) }, true, false},
		{"an assistant without its brain", func(k *talking) { k.a.away = true }, true, false},
		{"a timer for tomorrow", session(func(s *brain.SessionView) {
			s.State, s.Timers = brain.StateWaiting, []brain.Timer{{ID: "t", At: time.Now().Add(24 * time.Hour)}}
		}), false, false},
		{"a subscription and a watch", session(func(s *brain.SessionView) { s.Subs, s.Watches = make([]brain.Sub, 1), make([]brain.Watch, 1) }), false, false},
		{"another job at work", func(k *talking) {
			k.a.jobs = append(k.a.jobs, brain.SessionView{Thread: "j-2", State: brain.StateActive})
		}, false, false},
		{"Telegram", func(k *talking) {
			k.at = k.at.Add(29 * time.Minute)
			k.write(func(tx *applog.Tx) error {
				_, err := tx.Insert(applog.Row{Chat: applog.QuickChat, From: applog.FromAssistant, Via: "telegram", Text: "hi", Format: "plain"})
				return err
			})
		}, false, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			k := talk(t)
			tt.do(k)
			if k.after(29*time.Minute) && tt.name != "Telegram" {
				t.Fatal("ended before its time")
			}
			if over := k.after(2 * time.Minute); over == tt.holds {
				t.Fatalf("after half an hour: over %v", over)
			}
			if over := k.after(6 * time.Hour); over == tt.long {
				t.Errorf("after six hours: over %v", over)
			}
		})
	}
}

// The setting is read at each look, and a stop in the quiet time changes nothing.
func TestQuietSetting(t *testing.T) {
	t.Parallel()
	k := talk(t)
	set := func(quiet time.Duration) {
		t.Helper()
		if _, err := k.g.cfg.DB.Write().ExecContext(t.Context(), `UPDATE resources SET doc = json_set(doc, '$.quiet', ?) WHERE kind = ? AND id = ?`,
			quiet, setup.KindSettings, setup.SettingsTopics); err != nil {
			t.Fatal(err)
		}
	}
	set(2 * time.Hour)
	if k.after(time.Hour) {
		t.Fatal("ended before the new time")
	}
	k.o = New(Config{DB: k.g.cfg.DB, App: k.g.cfg.App}).dispatcher("me") // another start
	k.o.a = k.a
	if k.after(30 * time.Minute) {
		t.Fatal("ended with gaps to close")
	}
	k.o.settled.Store(true)
	if k.after(0) {
		t.Fatal("the restart counted as quiet")
	}
	set(5 * time.Minute)
	if !k.after(0) {
		t.Fatal("the open talk has the old time")
	}
}

// Each ended talk gets a topic with its first words, also when a stop came
// between.
func TestEndedTalkGetsItsTopic(t *testing.T) {
	t.Parallel()
	k := talk(t)
	k.write(func(tx *applog.Tx) error { return tx.EndTalk(k.talk) })
	k.after(0)
	r, err := k.g.cfg.App.Row(t.Context(), "me", 1)
	if err != nil || r.Topic == 0 {
		t.Fatalf("%+v, %v", r, err)
	}
	s, err := k.g.cfg.App.TopicSnapshot(t.Context(), "me", 1, 1)
	if err != nil || len(s.Chats) != 2 || s.Chats[1].Topic.Title != "hello" {
		t.Errorf("%+v, %v", s, err)
	}
}

func TestFirstWords(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		row  applog.Row
		want string
	}{
		{applog.Row{Text: "Find two hotels\n near  the river"}, "Find two hotels near the river"},
		{applog.Row{Text: "Find two hotels near the river, not too expensive"}, "Find two hotels near the river, not…"},
		{applog.Row{Text: strings.Repeat("ä", 60)}, strings.Repeat("ä", 39) + "…"},
		{applog.Row{Attachment: &applog.File{Kind: appfiles.KindPhoto, Name: "a.jpg"}}, "Photo"},
		{applog.Row{Attachment: &applog.File{Kind: appfiles.KindDocument, Name: "plan.pdf"}}, "plan.pdf"},
		{applog.Row{Attachment: &applog.File{Kind: appfiles.KindVoice}}, "Voice message"},
		{applog.Row{Text: "Water the roses", Attachment: &applog.File{Kind: appfiles.KindVoice}}, "Water the roses"},
		{applog.Row{}, "Talk"},
	} {
		if got := firstWords(tt.row); got != tt.want || utf8.RuneCountInString(got) > titleWords {
			t.Errorf("%q, want %q", got, tt.want)
		}
	}
}

// What the Front is told of a chat has its limits.
func TestContextLimits(t *testing.T) {
	t.Parallel()
	var rows []applog.Row
	for range 12 {
		rows = append(rows, applog.Row{From: applog.FromAssistant, Text: strings.Repeat("word ", 200)})
	}
	got := lines(rows, 1000)
	if len(got) != 3 {
		t.Errorf("%d lines", len(got))
	}
	for _, l := range got {
		if n := utf8.RuneCountInString(l.Text); n > lineChars || !strings.HasSuffix(l.Text, "word…") {
			t.Errorf("a line of %d: %q", n, l.Text)
		}
	}
}

// An answer to a message or a job of a deleted topic goes to the Quick Chat and
// holds up nothing; news of a job whose talk has its topic is in both.
func TestDeliveryHomes(t *testing.T) {
	t.Parallel()
	k := talk(t)
	store := func(turn, job, re string) applog.Row {
		t.Helper()
		d := delivery{Delivery: front.Delivery{Kind: front.KindSend, Target: front.SourceApp, Re: re, N: 1, Text: "Here.", Job: job}, turn: turn}
		if _, err := k.o.store(t.Context(), d, true); err != nil {
			t.Fatal(err)
		}
		rows, _, err := k.g.cfg.App.History(t.Context(), "me", applog.QuickChat, 0, 200)
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(rows, func(r applog.Row) bool { return r.Turn == turn })
		if i < 0 {
			return applog.Row{}
		}
		return rows[i]
	}
	if r := store("t-1", "j-1", "n-1"); r.Talk != k.talk || r.Topic != 0 {
		t.Errorf("in the talk: %+v", r)
	}
	if !k.after(31 * time.Minute) {
		t.Fatal("not ended")
	}
	late := store("t-2", "j-1", "n-2")
	if late.Chat != applog.QuickChat || late.Topic == 0 {
		t.Fatalf("a late answer: %+v", late)
	}
	archived := true
	if _, err := k.g.cfg.App.ChangeTopic(t.Context(), "me", late.Topic, nil, &archived); err != nil {
		t.Fatal(err)
	}
	if again := store("t-3", "j-1", "n-3"); again.Topic != late.Topic {
		t.Errorf("a later one: %+v", again)
	}
	s, err := k.g.cfg.App.TopicSnapshot(t.Context(), "me", 1, 1)
	if err != nil || len(s.Chats) != 2 || s.Chats[1].Topic.Archived || s.Chats[0].Unread != 3 || s.Chats[1].Unread != 3 || s.UnreadTotal != 3 {
		t.Errorf("%+v, %v", s, err)
	}
	if _, err := k.g.cfg.App.MarkRead(t.Context(), "me", late.Topic, late.ID+10); err != nil {
		t.Fatal(err)
	}
	if s, err = k.g.cfg.App.TopicSnapshot(t.Context(), "me", 1, 1); err != nil || s.Chats[0].Unread != 0 || s.UnreadTotal != 0 {
		t.Errorf("read in the topic: %+v, %v", s, err)
	}
	if err := k.g.cfg.App.DeleteTopic(t.Context(), "me", late.Topic); err != nil {
		t.Fatal(err)
	}
	if r := store("t-4", "j-1", "n-4"); r.Chat != applog.QuickChat || r.Topic != 0 {
		t.Errorf("after the delete: %+v", r)
	}
	if r := store("t-5", "", "app-1"); r.Chat != applog.QuickChat || r.Topic != 0 {
		t.Errorf("to a message that is gone: %+v", r)
	}
}

// Each chat has a progress of its own.
func TestProgressOfEachChat(t *testing.T) {
	t.Parallel()
	k := talk(t)
	c, _, err := k.g.cfg.App.CreateTopic(t.Context(), "me", 50, "Kitchen", 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	k.write(func(tx *applog.Tx) error {
		return tx.SetJob("j-2", applog.Job{Source: front.SourceApp, Row: 1, Chat: c.ID})
	})
	k.emit(wakeOf("j-1", "w-1"), wakeOf("j-2", "w-2"), turnOf("j-2", "w-2"))
	k.now()
	v, _ := k.g.Progress("me")
	if len(v.Open) != 2 || v.Open[0].Chat != applog.QuickChat || v.Open[1].Chat != c.ID || v.Open[1].Topic != c.ID || v.Open[0].Topic != 0 {
		t.Fatalf("%+v", v)
	}
	first, second := v.Open[0].ID, v.Open[1].ID
	k.emit(turnEnd("j-2", ""))
	k.over(second, OutcomeNoMessage)
	if v, _ := k.g.Progress("me"); len(v.Open) != 1 || v.Open[0].ID != first {
		t.Errorf("the other: %+v", v)
	}
}

// News of a long job doesn't keep a talk going for ever: six hours after the
// operator's last message it ends, but not while one of theirs waits.
func TestNewsHoldsNoTalkForever(t *testing.T) {
	t.Parallel()
	for _, waits := range []bool{false, true} {
		k := talk(t)
		k.a.jobs[0].Workers = []string{"w-1"}
		if waits {
			k.send(2)
		}
		var open time.Duration
		for open < 10*time.Hour && !k.after(29*time.Minute) {
			open += 29 * time.Minute
			k.write(func(tx *applog.Tx) error {
				_, err := tx.Insert(applog.Row{Chat: applog.QuickChat, Talk: k.talk, From: applog.FromAssistant, Text: "Half done.", Format: "plain"})
				return err
			})
		}
		if ends := open < 10*time.Hour; ends == waits || ends && (open < applog.Hold-29*time.Minute || open > applog.Hold) {
			t.Errorf("a message waits %v: open for %v", waits, open)
		}
	}
}

// A job that goes on in another chat, or outside the app, has not failed where it
// was, also while a message is answered in the app.
func TestProgressOfAMovedJob(t *testing.T) {
	t.Parallel()
	for _, out := range []bool{false, true} {
		k := talk(t)
		c, _, err := k.g.cfg.App.CreateTopic(t.Context(), "me", 50, "Kitchen", 0, nil)
		if err != nil {
			t.Fatal(err)
		}
		home := applog.Job{Source: front.SourceApp, Row: 1, Chat: c.ID}
		k.write(func(tx *applog.Tx) error { return tx.SetJob("j-2", home) })
		k.emit(wakeOf("j-2", "w-2"), turnOf("j-2", "w-2"))
		p := k.open(ProgressWorking)
		if p.Chat != c.ID {
			t.Fatalf("%+v", p)
		}
		k.send(2)
		home.Chat = applog.QuickChat
		if out {
			home = applog.Job{Source: "telegram_chat"}
		}
		k.write(func(tx *applog.Tx) error { return tx.SetJob("j-2", home) })
		k.over(p.ID, OutcomeReplaced)
	}
}

// A topic nobody had a talk in is no talk the Front may have heard, also when
// the first talk's id is the one that rows without a talk would be named by.
func TestContextOfATopicWithoutTalks(t *testing.T) {
	t.Parallel()
	k := talk(t)
	if k.talk != 1 {
		t.Fatalf("the first talk is %d", k.talk)
	}
	c, _, err := k.g.cfg.App.CreateTopic(t.Context(), "me", 50, "Kitchen", 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	var row applog.Row
	for i, text := range []string{"tiles", "and paint?"} {
		a, _, err := k.g.cfg.App.Accept(t.Context(), "me", applog.Send{ClientID: int64(10 + i), Chat: c.ID, Written: k.at, Text: text, Format: "plain"})
		if err != nil {
			t.Fatal(err)
		}
		k.done(a.ID)
		if row, err = k.g.cfg.App.Row(t.Context(), "me", a.ID); err != nil {
			t.Fatal(err)
		}
	}
	if got := k.o.context(t.Context(), row); got == nil || len(got.Lines) == 0 || got.Talk != "" {
		t.Errorf("%+v", got)
	}
}

// The jobs of a topic are told newest first, each by the start of its task on one
// line.
func TestContextSaysWhatJobsAre(t *testing.T) {
	t.Parallel()
	k := talk(t)
	c, _, err := k.g.cfg.App.CreateTopic(t.Context(), "me", 50, "Kitchen", 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	var row applog.Row
	for i, job := range []string{"j-tiles", "j-oven", ""} {
		a, _, err := k.g.cfg.App.Accept(t.Context(), "me", applog.Send{ClientID: int64(10 + i), Chat: c.ID, Written: k.at, Text: "go on", Format: "plain"})
		if err != nil {
			t.Fatal(err)
		}
		k.done(a.ID)
		if job != "" {
			k.write(func(tx *applog.Tx) error {
				return tx.SetJob(job, applog.Job{Source: front.SourceApp, Row: a.ID, Chat: c.ID})
			})
		}
		if row, err = k.g.cfg.App.Row(t.Context(), "me", a.ID); err != nil {
			t.Fatal(err)
		}
	}
	k.a.jobs = []brain.SessionView{
		{Thread: "j-tiles", Purpose: "Get quotes for <tiles>:\n\tabout 14 square metres, from three shops in the old town"},
		{Thread: "j-oven", Purpose: "Compare ovens"},
	}
	want := []front.ContextJob{
		{Thread: "j-oven", Is: "Compare ovens"},
		{Thread: "j-tiles", Is: "Get quotes for <tiles>: about 14 square metres, from three…"},
	}
	got := k.o.context(t.Context(), row)
	if got == nil || !slices.Equal(got.Jobs, want) {
		t.Errorf("%+v", got)
	}
}

// The Front is told of the jobs that the brain still has, and that a topic is a
// talk it may have heard.
func TestContextOfAChat(t *testing.T) {
	t.Parallel()
	k := talk(t)
	k.write(func(tx *applog.Tx) error {
		return tx.SetJob("j-old", applog.Job{Source: front.SourceApp, Row: 1, Chat: applog.QuickChat, Talk: k.talk})
	})
	of := func(id int64) *front.Context {
		t.Helper()
		r, err := k.g.cfg.App.Row(t.Context(), "me", id)
		if err != nil {
			t.Fatal(err)
		}
		c := k.o.context(t.Context(), r)
		if c == nil || len(c.Lines) == 0 {
			t.Fatalf("%+v", c)
		}
		return c
	}
	next := k.send(2)
	if c := of(next.ID); !slices.Equal(c.Jobs, []front.ContextJob{{Thread: "j-1"}}) || c.Key != talkKey(k.talk) {
		t.Errorf("in the talk: %+v", c)
	}
	k.done(next.ID)
	if !k.after(31 * time.Minute) {
		t.Fatal("not ended")
	}
	r, err := k.g.cfg.App.Row(t.Context(), "me", next.ID)
	if err != nil {
		t.Fatal(err)
	}
	send := func(client int64) int64 {
		t.Helper()
		a, _, err := k.g.cfg.App.Accept(t.Context(), "me", applog.Send{ClientID: client, Chat: r.Topic, Written: k.at, Text: "and then?", Format: "plain"})
		if err != nil {
			t.Fatal(err)
		}
		k.done(a.ID)
		return a.ID
	}
	if c := of(send(3)); c.Talk != talkKey(k.talk) || !c.Topic {
		t.Errorf("going on in the topic: %+v", c)
	}
	if c := of(send(4)); c.Talk != "" {
		t.Errorf("what was written in the topic isn't the talk's: %+v", c)
	}
}
