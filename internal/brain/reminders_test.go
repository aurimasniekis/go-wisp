package brain

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/front"
)

func byPlace(context.Context) (bool, error) { return true, nil }

// reminders are the notes that say that a question is still open.
func reminders(r *rig) []front.Note {
	return slices.DeleteFunc(slices.Clone(r.Notes()), func(n front.Note) bool { return n.Reminds == "" })
}

// TestOneReminderPerPlace: the operator is told that a question is still open
// once in each place, however often they answer there, and the session every
// time.
func TestOneReminderPerPlace(t *testing.T) {
	var envs []string
	r, fw := deployRig(t, Config{ByPlace: byPlace}, func(text string, call callFunc) {
		envs = append(envs, text)
		if allowPerm(call, "p1") != allowedOnce {
			askAbout(call, "Go ahead?", "p1")
		}
	})
	fw.ask("w-1", perm(r, "p1"))
	r.quiet(t)
	notes := r.Notes()
	q := notes[len(notes)-1].ID
	r.sup.Seen("telegram_chat", q)
	for i, source := range []string{front.PlaceCall, front.PlaceCall, front.PlaceCall, "web_chat", "web_chat", front.PlaceCall} {
		r.clock.Advance(time.Second)
		task := said(r, "yes")
		task.Source = source
		r.task(t, task)
		want := 1
		if i > 2 {
			want = 2
		}
		if got := len(reminders(r)); got != want {
			t.Fatalf("yes %d, in %s: %d reminders, want %d", i+1, source, got, want)
		}
		r.sup.Seen("telegram_chat", reminders(r)[want-1].ID)
		if last := envs[len(envs)-1]; !strings.Contains(last, missedNotice) {
			t.Errorf("yes %d: the session wasn't told: %s", i+1, last)
		}
	}
	if len(fw.decided) != 0 {
		t.Errorf("decided %q", fw.decided)
	}
	for _, n := range reminders(r) {
		// What is for the Front only is not in the note's text.
		if n.Reminds != q || strings.Contains(n.Text, "Whoever passes") {
			t.Errorf("reminder %+v", n)
		}
	}
}

// TestReminderNeverArrived: no second note is written for a place, and until the
// first is known to have arrived the session isn't told that they were told.
func TestReminderNeverArrived(t *testing.T) {
	var envs []string
	st := &memStore{m: map[string]SessionView{}}
	r, fw := deployRig(t, Config{Store: st, KeepWarm: true, ByPlace: byPlace}, func(text string, call callFunc) {
		envs = append(envs, text)
		if allowPerm(call, "p1") != allowedOnce {
			askAbout(call, "Go ahead?", "p1")
		}
	})
	fw.ask("w-1", perm(r, "p1"))
	r.quiet(t)
	notes := r.Notes()
	q := notes[len(notes)-1].ID
	r.sup.Seen("telegram_chat", q)
	say := func(source, want string) {
		t.Helper()
		r.clock.Advance(time.Second)
		task := said(r, "yes")
		task.Source = source
		r.task(t, task)
		if last := envs[len(envs)-1]; !strings.Contains(last, want) {
			t.Errorf("in %s the session got %s", source, last)
		}
	}
	say("web_chat", missedNotice) // the note goes out now
	for range 3 {
		say("web_chat", untoldNotice)
	}
	if n := len(reminders(r)); n != 1 {
		t.Fatalf("%d reminders", n)
	}
	// It arrives, on another channel than the words came from.
	r.sup.Seen("telegram_chat", reminders(r)[0].ID)
	say("web_chat", missedNotice)
	if v := r.session(t, "J1").Question; len(v.Unarrived) != 0 || len(v.Seen) != 1 {
		t.Errorf("after it arrived: unarrived %v, seen %v", v.Unarrived, v.Seen)
	}
	if len(reminders(r)) != 1 || len(fw.decided) != 0 {
		t.Errorf("%d reminders, decided %q", len(reminders(r)), fw.decided)
	}
}

// TestHowToAnswer: the advice fits a call, where nobody can reply to a message,
// and a question that arrived nowhere, where only a reply counts.
func TestHowToAnswer(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, tc := range []struct {
		name, place string
		seen        []string
		want        string
	}{
		{"written", "web", []string{"telegram"}, "write the answer again where the question was asked"},
		{"written, arrived nowhere", "web", nil, "only a reply counts"},
		{"in a call", front.PlaceCall, []string{"telegram"}, "A call can't reply to a message"},
		{"in a call, arrived nowhere", front.PlaceCall, nil, "arrived nowhere, and a call can't reply"},
		{"in a call, where it came since", front.PlaceCall, []string{front.PlaceCall}, "say the answer again"},
	} {
		q := &Question{Seen: map[string]time.Time{}}
		for _, p := range tc.seen {
			q.Seen[p] = at
		}
		if got := q.howToAnswer(tc.place); !strings.Contains(got, tc.want) {
			t.Errorf("%s: %q", tc.name, got)
		}
	}
}

// TestTwoTasksOfOneReply: the Front makes two tasks of one reply to a reminder,
// and the second comes when the first has closed the question. It is the same
// reply still, and takes back no yes of its own.
func TestTwoTasksOfOneReply(t *testing.T) {
	for _, to := range []string{"question", "reminder"} {
		t.Run(to, func(t *testing.T) {
			var out string
			turns := 0
			r, fw := deployRig(t, Config{KeepWarm: true, ByPlace: byPlace}, func(_ string, call callFunc) {
				switch turns++; turns {
				case 1:
					askAbout(call, "Go ahead?", "p1")
				case 4:
					out = allowPerm(call, "p1")
				}
			})
			fw.ask("w-1", perm(r, "p1"))
			r.quiet(t)
			notes := r.Notes()
			q := notes[len(notes)-1].ID
			r.sup.Seen("telegram_chat", q)
			r.answer(t, "yes") // from elsewhere
			r.clock.Advance(time.Second)
			task := said(r, "yes")
			task.Re, task.ReplyTo = "m9", q
			if to == "reminder" {
				task.ReplyTo = reminders(r)[0].ID
			}
			r.task(t, task)
			task.Text = "and go on"
			r.task(t, task)
			if out != allowedOnce || len(fw.decided) != 1 {
				t.Errorf("told %q, decided %q", out, fw.decided)
			}
		})
	}
}

// TestNoSecondReminderAfterARestart: the turn that reminded is cut and its words
// are given again.
func TestNoSecondReminderAfterARestart(t *testing.T) {
	old := restartWait
	restartWait = 50 * time.Millisecond
	t.Cleanup(func() { restartWait = old })
	cfg := Config{Store: &memStore{m: map[string]SessionView{}}, ByPlace: byPlace}
	r := newRig(t, cfg)
	r.on("buy milk", func(_ *testing.T, n int, _ string, call callFunc) {
		if n == 1 {
			askOperator(call, "Which shop?", "normal")
		}
	})
	task := said(r, "buy milk")
	task.New = true
	r.task(t, task)
	started := make(chan struct{})
	r.eng.block = func(ctx context.Context, _ string) {
		close(started)
		<-ctx.Done()
	}
	r.clock.Advance(time.Second)
	if err := r.sup.Task(said(r, "the near one")); err != nil {
		t.Fatal(err)
	}
	<-started
	if err := r.sup.Close(); err != nil {
		t.Fatal(err)
	}
	if n := len(reminders(r)); n != 1 {
		t.Fatalf("before the stop %d reminders", n)
	}
	var env string
	eng := &fakeEngine{t: t, scripts: map[string]script{}, turns: map[string][]string{}}
	eng.block = func(context.Context, string) {}
	r = newRigAt(t, cfg, eng, r.clock.Now().Add(time.Second))
	r.quiet(t)
	for _, turns := range eng.turns {
		env += strings.Join(turns, "")
	}
	if !strings.Contains(env, "the near one") {
		t.Fatalf("the words weren't given again: %q", env)
	}
	if n := len(reminders(r)); n != 0 {
		t.Errorf("after the start %d reminders more", n)
	}
}

// TestOneFailedReadIsNotForEver: a question counts by place while the sign can't
// be read, and no longer once it says that the operator never used the app.
func TestOneFailedReadIsNotForEver(t *testing.T) {
	var err error
	r, fw := deployRig(t, Config{ByPlace: func(context.Context) (bool, error) { return false, err }}, func(_ string, call callFunc) {
		if allowPerm(call, "p1") != allowedOnce {
			askAbout(call, "Go ahead?", "p1")
		}
	})
	fw.ask("w-1", perm(r, "p1"))
	r.quiet(t)
	notes := r.Notes()
	r.sup.Shown(notes[len(notes)-1].ID)
	err = errors.New("the database is stuck")
	r.answer(t, "yes")
	if len(fw.decided) != 0 {
		t.Fatalf("unreadable: decided %q", fw.decided)
	}
	err = nil
	r.answer(t, "yes")
	if len(fw.decided) != 1 {
		t.Errorf("read again: decided %q", fw.decided)
	}
}
