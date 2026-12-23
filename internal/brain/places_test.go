package brain

import (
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
		{"one place", &Question{Seen: seen}, words("ios", 0), false},
		{"after it arrived there", &Question{Twice: true, Seen: seen}, words("telegram", time.Second), false},
		{"in the same second", &Question{Twice: true, Seen: seen}, words("telegram", time.Second/2), true},
		{"before it arrived there", &Question{Twice: true, Seen: seen}, words("telegram", -time.Second), true},
		{"it never arrived there", &Question{Twice: true, Seen: seen}, words("ios", time.Hour), true},
		{"it arrived nowhere", &Question{Twice: true}, words("telegram", time.Hour), true},
		{"in a call, in the same second", &Question{Twice: true, Seen: seen}, words(front.PlaceCall, time.Second/2), false},
		{"in a call, while it was said", &Question{Twice: true, Seen: seen}, words(front.PlaceCall, -time.Second/2), true},
		{"a reply", &Question{Twice: true, Seen: seen}, reply, false},
		{"not the operator's words", &Question{Twice: true, Seen: seen}, Wake{Place: "ios"}, false},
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
	r, fw := deployRig(t, Config{}, func(text string, call callFunc) {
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
	r.sup.Twice(q)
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
	if last := envs[len(envs)-1]; !strings.Contains(last, asideNotice) {
		t.Errorf("the session wasn't told: %s", last)
	}
	if last := got[len(got)-1]; !strings.Contains(last, "asked in two places") {
		t.Errorf("it was told %q", last)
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
