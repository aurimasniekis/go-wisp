package brain

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/front"
)

// TestMissed: which words can answer a question by where it had arrived.
func TestMissed(t *testing.T) {
	t0 := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	seen := map[string]time.Time{"telegram": t0, front.PlaceCall: t0}
	words := func(place string, after time.Duration) Wake {
		return Wake{Said: "yes", Place: place, At: t0.Add(after)}
	}
	reply := words("ios", 0)
	reply.ReplyTo = "note-1"
	for _, tc := range []struct {
		name string
		q    *Question
		w    Wake
		want bool
	}{
		{"no question", nil, words("ios", 0), false},
		{"not by place", &Question{Seen: seen}, words("ios", 0), false},
		{"after it arrived there", &Question{ByPlace: true, Seen: seen}, words("telegram", time.Second), false},
		{"in the same second", &Question{ByPlace: true, Seen: seen}, words("telegram", time.Second/2), true},
		{"before it arrived there", &Question{ByPlace: true, Seen: seen}, words("telegram", -time.Second), true},
		{"it never arrived there", &Question{ByPlace: true, Seen: seen}, words("ios", time.Hour), true},
		{"it arrived nowhere", &Question{ByPlace: true}, words("telegram", time.Hour), true},
		{"in a call, in the same second", &Question{ByPlace: true, Seen: seen}, words(front.PlaceCall, time.Second/2), false},
		{"in a call, while it was said", &Question{ByPlace: true, Seen: seen}, words(front.PlaceCall, -time.Second/2), true},
		{"a reply", &Question{ByPlace: true, Seen: seen}, reply, false},
		{"not the operator's words", &Question{ByPlace: true, Seen: seen}, Wake{Place: "ios"}, false},
	} {
		if got := tc.q.missed(tc.w); got != tc.want {
			t.Errorf("%s: missed = %v", tc.name, got)
		}
	}
}

// TestTwoPlaces: words from where a question had not arrived allow nothing and
// leave it open, the session is told so, and later ones from there answer it.
func TestTwoPlaces(t *testing.T) {
	var envs, got []string
	r, fw := deployRig(t, Config{ByPlace: func(context.Context) (bool, error) { return true, nil }}, func(text string, call callFunc) {
		envs = append(envs, text)
		if out := allowPerm(call, "p1"); out != allowedOnce {
			got = append(got, out)
			askAbout(call, "It wants to deploy. Go ahead?", "p1")
		}
	})
	fw.ask("w-1", perm(r, "p1"))
	r.quiet(t)
	notes := r.Notes()
	q := notes[len(notes)-1].ID
	r.sup.Shown(q)
	r.sup.Seen("web_chat", q)
	say := func(source string) {
		t.Helper()
		r.clock.Advance(time.Second)
		task := said(r, "yes")
		task.Source = source
		r.task(t, task)
	}
	say("telegram_chat")
	if len(fw.decided) != 0 || r.session(t, "J1").Question == nil {
		t.Fatalf("a yes from elsewhere: decided %q, question %+v", fw.decided, r.session(t, "J1").Question)
	}
	if last := envs[len(envs)-1]; !strings.Contains(last, missedNotice) {
		t.Errorf("the session wasn't told: %s", last)
	}
	if last := got[len(got)-1]; !strings.Contains(last, "how to answer") {
		t.Errorf("it was told %q", last)
	}
	notes = r.Notes()
	if n := notes[len(notes)-1]; n.Kind != front.NoteTell || !n.Outside || !strings.Contains(n.Text, "still open: It wants to deploy. Go ahead?") {
		t.Errorf("the operator was told %+v", n)
	}
	r.sup.Seen("telegram_chat", q)
	first := r.session(t, "J1").Question.Seen["telegram_chat"]
	r.clock.Advance(time.Second)
	r.sup.Seen("telegram_chat", q)
	if at := r.session(t, "J1").Question.Seen["telegram_chat"]; !at.Equal(first) {
		t.Errorf("a second time moved it from %v to %v", first, at)
	}
	say("telegram_chat")
	if len(fw.decided) != 1 || !strings.Contains(fw.decided[0], "allow=true") {
		t.Errorf("a yes from where it arrived: decided %q, told %q", fw.decided, got)
	}
}

// TestUsesTheApp: whether questions count by place is asked before each turn until
// it is so. While it can't be read they do.
func TestUsesTheApp(t *testing.T) {
	failed := errors.New("the database is stuck")
	for _, tc := range []struct {
		name  string
		uses  bool
		err   error
		opens bool
	}{
		{"never used it", false, nil, false},
		{"used it since", true, nil, true},
		{"unreadable", false, failed, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var uses bool
			var err error
			r, fw := deployRig(t, Config{ByPlace: func(context.Context) (bool, error) { return uses, err }}, func(_ string, call callFunc) {
				if allowPerm(call, "p1") != allowedOnce {
					askAbout(call, "Go ahead?", "p1")
				}
			})
			fw.ask("w-1", perm(r, "p1"))
			r.quiet(t)
			notes := r.Notes()
			r.sup.Seen("telegram_chat", notes[len(notes)-1].ID)
			uses, err = tc.uses, tc.err
			r.answer(t, "yes") // from elsewhere
			if open := r.session(t, "J1").Question != nil; open != tc.opens || open == (len(fw.decided) > 0) {
				t.Fatalf("open %v, decided %q", open, fw.decided)
			}
			if told := len(r.Notes()) - len(notes); (told == 1) != tc.opens {
				t.Errorf("%d notes more", told)
			}
		})
	}
}

// TestReplyToAReminder: a reply to the note that says that the question is still
// open answers it, after a restart too.
func TestReplyToAReminder(t *testing.T) {
	st := &memStore{m: map[string]SessionView{}}
	cfg := Config{Store: st, ByPlace: func(context.Context) (bool, error) { return true, nil }}
	r := newRig(t, cfg)
	r.on("buy milk", func(_ *testing.T, n int, _ string, call callFunc) {
		if n == 1 {
			askOperator(call, "Which shop?", "normal")
		}
	})
	task := said(r, "buy milk")
	task.New = true
	r.task(t, task)
	r.answer(t, "the near one")
	notes := r.Notes()
	reminder := notes[len(notes)-1]
	if r.session(t, "J1").Question == nil || !strings.Contains(reminder.Text, "still open") {
		t.Fatalf("notes %+v", notes)
	}
	if err := r.sup.Close(); err != nil {
		t.Fatal(err)
	}
	r = newRigAt(t, cfg, &fakeEngine{t: t, scripts: map[string]script{}, turns: map[string][]string{}}, r.clock.Now().Add(time.Second))
	reply := said(r, "the near one")
	reply.ReplyTo = reminder.ID
	r.task(t, reply)
	if q := r.session(t, "J1").Question; q != nil {
		t.Errorf("still open: %+v", q)
	}
}
