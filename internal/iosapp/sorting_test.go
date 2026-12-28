package iosapp

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/claude/headless"

	"github.com/aurimasniekis/go-wisp/internal/applog"
)

// judged is a fake model: it answers each call with the next of answers, the
// last one for ever.
type judged struct {
	answers []func(ctx context.Context) (string, float64, error)
	calls   int
	inputs  []string
}

func (j *judged) ask(ctx context.Context, model, system, input string) (string, float64, error) {
	a := j.answers[min(j.calls, len(j.answers)-1)]
	j.calls++
	j.inputs = append(j.inputs, input)
	return a(ctx)
}

func says(answer string) func(context.Context) (string, float64, error) {
	return func(context.Context) (string, float64, error) { return answer, 0.001, nil }
}

func fails(err error) func(context.Context) (string, float64, error) {
	return func(context.Context) (string, float64, error) { return "", 0.001, err }
}

const (
	keeps = `{"keep":true,"title":"A shed","why":"A plan."}`
	drops = `{"keep":false,"title":"A greeting","why":"Only a hello."}`
)

// sorting is talk with a fake model whose retries are due at the next look.
func sorting(t *testing.T, answers ...func(context.Context) (string, float64, error)) (*talking, *judged) {
	t.Helper()
	k := talk(t)
	j := &judged{answers: answers}
	k.g.cfg.Sorter, k.g.cfg.SortWaits = j.ask, [2]time.Duration{}
	return k, j
}

func (k *talking) talks() []applog.SortedTalk {
	k.t.Helper()
	got, err := k.g.cfg.App.Talks(k.t.Context(), "me", 100)
	if err != nil {
		k.t.Fatal(err)
	}
	return got
}

// topics are the titles of the chats that aren't the Quick Chat, by id.
func (k *talking) topics() map[int64]applog.Topic {
	k.t.Helper()
	s, err := k.g.cfg.App.TopicSnapshot(k.t.Context(), "me", 1, 0)
	if err != nil {
		k.t.Fatal(err)
	}
	out := map[int64]applog.Topic{}
	for _, c := range s.Chats {
		if c.ID != applog.QuickChat {
			out[c.ID] = c.Topic
		}
	}
	return out
}

// sorted checks that the talk has its one topic, and returns both.
func (k *talking) sorted() (applog.SortedTalk, applog.Topic) {
	k.t.Helper()
	talks, topics := k.talks(), k.topics()
	if len(talks) != 1 || talks[0].State != applog.TalkSorted || len(topics) != 1 {
		k.t.Fatalf("talks %+v, topics %+v", talks, topics)
	}
	return talks[0], topics[talks[0].Topic]
}

func TestSortedByTheModel(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, answer, title, topic string
		keep                       bool
	}{
		{"kept", keeps, "A shed", "A shed", true},
		{"small", drops, "A greeting", "Small things", false},
		{"no title", `{"keep":true}`, "hello", "hello", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			k, j := sorting(t, says(tc.answer))
			k.after(31 * time.Minute)
			k.after(time.Minute)
			got, topic := k.sorted()
			if j.calls != 1 || got.Keep != tc.keep || got.Title != tc.title || topic.Title != tc.topic || topic.Small == tc.keep ||
				got.Model != "haiku" || got.Cost != 0.001 || got.Tries != 1 {
				t.Errorf("%d calls, %+v, %+v", j.calls, got, topic)
			}
			if j.inputs[0] != `{"by":"operator","text":"hello"}` {
				t.Errorf("told %q", j.inputs[0])
			}
		})
	}
}

// A model that is down, slow or answers nonsense is asked three times; then the
// talk has its topic with its first words all the same.
func TestModelThatFails(t *testing.T) {
	t.Parallel()
	slow := func(ctx context.Context) (string, float64, error) {
		<-ctx.Done()
		return "", 0.001, ctx.Err()
	}
	for _, tc := range []struct {
		name  string
		model func(context.Context) (string, float64, error)
		why   string
		calls int
	}{
		{"down", fails(errors.New("boom")), "the call failed", 3},
		{"slow", slow, "no answer in time", 3},
		{"nonsense", says("I would keep it."), "not the JSON", 3},
		{"not installed", fails(headless.ErrNotFound), "not installed", 1},
		{"refused", fails(&headless.ResultError{APIErrorStatus: 401}), "sign-in", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			k, j := sorting(t, tc.model)
			if tc.name == "slow" {
				k.g.cfg.SortLimit = 50 * time.Millisecond
			}
			k.after(31 * time.Minute)
			for range 4 {
				k.after(time.Minute)
			}
			got, topic := k.sorted()
			if j.calls != tc.calls || got.Tries != tc.calls || !got.Keep || topic.Title != "hello" || topic.Small ||
				!strings.Contains(got.Why, tc.why) || got.Cost < 0.001*float64(tc.calls)-1e-9 {
				t.Errorf("%d calls, %+v, %+v", j.calls, got, topic)
			}
		})
	}
}

// The second call waits for its time, and so does the third; a talk that waits
// holds up no other, and has no topic meanwhile.
func TestSortRetryWaits(t *testing.T) {
	t.Parallel()
	k, j := sorting(t, fails(errors.New("boom")), says(keeps))
	k.g.cfg.SortWaits = [2]time.Duration{time.Hour, time.Hour}
	k.after(31 * time.Minute)
	k.after(time.Minute)
	if talks := k.talks(); j.calls != 1 || talks[0].State != applog.TalkEnded || len(k.topics()) != 0 {
		t.Fatalf("%d calls, %+v", j.calls, talks)
	}
	k.done(k.send(2).ID)
	k.after(31 * time.Minute)
	if talks := k.talks(); j.calls != 2 || len(talks) != 2 || talks[0].State != applog.TalkSorted || talks[1].State != applog.TalkEnded {
		t.Fatalf("%d calls, %+v", j.calls, talks)
	}
	clear(k.o.again) // its time has come, or wisp started again
	k.after(time.Minute)
	if talks := k.talks(); j.calls != 3 || talks[1].State != applog.TalkSorted || talks[1].Tries != 2 {
		t.Fatalf("%d calls, %+v", j.calls, talks)
	}
}

// A kill during any of the calls: the talk is sorted exactly once, and after
// three of them without the model.
func TestKilledWhileSorting(t *testing.T) {
	t.Parallel()
	for kills := range 5 {
		killed := func(context.Context) (string, float64, error) { panic("killed") }
		var answers []func(context.Context) (string, float64, error)
		for range kills {
			answers = append(answers, killed)
		}
		k, j := sorting(t, append(answers, says(keeps))...)
		look := func() {
			defer func() { _ = recover() }()
			k.after(31 * time.Minute)
		}
		for range kills + 3 {
			look()
			clear(k.o.again) // a start forgets when the next try was due
		}
		got, topic := k.sorted()
		calls, title := min(kills+1, 3), "A shed"
		if kills >= 3 {
			title = "hello"
		}
		if j.calls != calls || topic.Title != title {
			t.Errorf("killed %d times: %d calls, %+v, %+v", kills, j.calls, got, topic)
		}
	}
}

// A stop during a call records nothing but the try.
func TestStoppedWhileSorting(t *testing.T) {
	t.Parallel()
	var k *talking
	k, _ = sorting(t, func(ctx context.Context) (string, float64, error) {
		k.g.stop()
		<-ctx.Done()
		return "", 0, ctx.Err()
	})
	k.after(31 * time.Minute)
	if talks := k.talks(); talks[0].State != applog.TalkEnded || talks[0].Tries != 1 || talks[0].Why != "" {
		t.Errorf("%+v", talks)
	}
}

func TestNothingSaidNeedsNoModel(t *testing.T) {
	t.Parallel()
	k, j := sorting(t, says(keeps))
	k.write(func(tx *applog.Tx) error {
		return tx.Change(k.talk, func(r *applog.Row) { r.Text = "" })
	})
	k.after(31 * time.Minute)
	got, topic := k.sorted()
	if j.calls != 0 || !topic.Small || got.Why != "Nothing was said." {
		t.Errorf("%d calls, %+v, %+v", j.calls, got, topic)
	}
}

// Health names the model after three talks in a row that it didn't sort.
func TestSortProblem(t *testing.T) {
	t.Parallel()
	k, j := sorting(t, fails(headless.ErrNotFound))
	k.after(31 * time.Minute)
	for i := range 2 {
		if err := k.g.SortProblem(); err != nil {
			t.Fatalf("after %d: %v", i+1, err)
		}
		k.done(k.send(int64(i + 2)).ID)
		k.after(31 * time.Minute)
	}
	if err := k.g.SortProblem(); err == nil || !strings.Contains(err.Error(), "last 3") || !strings.Contains(err.Error(), "not installed") {
		t.Fatalf("%v", err)
	}
	j.answers, j.calls = []func(context.Context) (string, float64, error){says(keeps)}, 0
	k.done(k.send(9).ID)
	k.after(31 * time.Minute)
	if err := k.g.SortProblem(); err != nil {
		t.Errorf("after one it sorted: %v", err)
	}
}

// Small things: a new small talk leaves an archived one archived and a renamed
// one with its name; a talk moved out takes what comes later along; after a
// delete the next small talk makes a new one.
func TestSmallThings(t *testing.T) {
	t.Parallel()
	k, _ := sorting(t, says(drops))
	k.after(31 * time.Minute)
	first, _ := k.sorted()
	small := first.Topic
	name, yes := "Odds and ends", true
	if _, err := k.g.cfg.App.ChangeTopic(t.Context(), "me", small, &name, &yes); err != nil {
		t.Fatal(err)
	}
	k.done(k.send(2).ID)
	k.after(31 * time.Minute)
	if got := k.topics(); len(got) != 1 || got[small].Title != name || !got[small].Archived {
		t.Fatalf("%+v", got)
	}
	moved, _, err := k.g.cfg.App.CreateTopic(t.Context(), "me", 50, "", k.talk, func(context.Context, []string) (bool, error) { return false, nil })
	if err != nil || moved.Topic.Title != "A greeting" {
		t.Fatalf("%+v, %v", moved, err)
	}
	var late int64
	k.write(func(tx *applog.Tx) error {
		r, err := tx.Insert(applog.Row{Chat: applog.QuickChat, Talk: k.talk, From: applog.FromAssistant, Text: "Done.", Format: "plain"})
		if err == nil {
			late = r[0].ID
		}
		return err
	})
	if r, err := k.g.cfg.App.Row(t.Context(), "me", late); err != nil || r.Topic != moved.ID {
		t.Fatalf("the late answer is in %d, not %d: %v", r.Topic, moved.ID, err)
	}
	if err := k.g.cfg.App.DeleteTopic(t.Context(), "me", small); err != nil {
		t.Fatal(err)
	}
	k.done(k.send(3).ID)
	k.after(31 * time.Minute)
	got := k.topics()
	if last := k.talks()[0]; last.Topic == small || !got[last.Topic].Small || got[last.Topic].Title != "Small things" {
		t.Errorf("%+v, %+v", last, got)
	}
}

// A topic made without a title is named by the model once, after its first
// answer; a title the operator typed meanwhile stays.
func TestNamingATopic(t *testing.T) {
	t.Parallel()
	named := says(`{"keep":false,"title":"Garden shed","why":"."}`)
	for _, tc := range []struct {
		name   string
		model  func(context.Context) (string, float64, error)
		during bool // the operator renames while the model writes
		title  string
		calls  int
	}{
		{"named", named, false, "Garden shed", 1},
		{"renamed meanwhile", named, true, "Mine", 1},
		{"down", fails(errors.New("boom")), false, "a shed", 3},
		{"no title", says(`{"keep":true}`), false, "a shed", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			k, j := sorting(t)
			c, _, err := k.g.cfg.App.CreateTopic(t.Context(), "me", 50, "", 0, nil)
			if err != nil {
				t.Fatal(err)
			}
			j.answers = append(j.answers, func(ctx context.Context) (string, float64, error) {
				if mine := "Mine"; tc.during {
					if _, err := k.g.cfg.App.ChangeTopic(ctx, "me", c.ID, &mine, nil); err != nil {
						t.Error(err)
					}
				}
				return tc.model(ctx)
			})
			a, _, err := k.g.cfg.App.Accept(t.Context(), "me", applog.Send{ClientID: 60, Chat: c.ID, Written: k.at, Text: "a shed", Format: "plain"})
			if err != nil {
				t.Fatal(err)
			}
			k.done(a.ID)
			if err := k.g.cfg.App.FirstTitle(t.Context(), "me", c.ID, "a shed"); err != nil {
				t.Fatal(err)
			}
			k.after(time.Minute)
			if j.calls != 0 {
				t.Fatal("named before it was answered")
			}
			k.write(func(tx *applog.Tx) error {
				_, err := tx.Insert(applog.Row{Chat: c.ID, From: applog.FromAssistant, Text: "How big?", Format: "plain"})
				return err
			})
			for range 5 {
				k.after(time.Minute)
			}
			// The talk of the test's setup has its topic too.
			got := k.topics()[c.ID]
			calls := 0
			for _, in := range j.inputs {
				if strings.Contains(in, "How big?") {
					calls++
				}
			}
			if calls != tc.calls || got.Title != tc.title || !slices.Contains([]string{applog.NamedByServer, applog.NamedByOperator}, got.NamedBy) {
				t.Errorf("%d calls, %+v", calls, got)
			}
		})
	}
}
