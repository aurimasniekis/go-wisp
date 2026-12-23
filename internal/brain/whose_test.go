package brain

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/front"
)

// twoJobs has J1 with a permission request it asked about, and J2 with a plain
// question asked before it, both shown.
func twoJobs(t *testing.T, cfg Config) (r *rig, fw *fakeWorkers, allow *[]string) {
	t.Helper()
	allow = &[]string{}
	r, fw = deployRig(t, cfg, func(text string, call callFunc) {
		if strings.Contains(text, "request p1") {
			askAbout(call, "Deploy it now?", "p1")
			return
		}
		*allow = append(*allow, allowPerm(call, "p1"))
	})
	r.on("order food", func(_ *testing.T, n int, _ string, call callFunc) {
		if n == 1 {
			askOperator(call, "Pizza tonight?", "high")
		} else {
			say(call, "Noted.")
		}
	})
	food := said(r, "order food")
	food.Thread, food.New = "J2", true
	r.task(t, food)
	r.clock.Advance(time.Second)
	fw.ask("w-1", perm(r, "p1"))
	r.quiet(t)
	return r, fw, allow
}

// TestYesForAnotherJobsQuestion: a plain "yes" allows nothing while another
// job's question may be what it was meant for. The operator is told once, and
// what they write after that counts, as does a reply.
func TestYesForAnotherJobsQuestion(t *testing.T) {
	last := func(r *rig) front.Note { n := r.Notes(); return n[len(n)-1] }
	yes := func(r *rig, t *testing.T, replyTo string) {
		t.Helper()
		r.clock.Advance(time.Second)
		w := said(r, "yes")
		w.ReplyTo = replyTo
		r.task(t, w)
	}
	refused := func(t *testing.T, r *rig, fw *fakeWorkers, rival string) {
		t.Helper()
		if n := last(r); len(fw.decided) != 0 || n.Reminds == "" || !strings.Contains(n.Text, "Deploy it now?") || !strings.Contains(n.Text, rival) {
			t.Fatalf("decided = %v, last note = %+v", fw.decided, n)
		}
	}
	allowed := func(t *testing.T, fw *fakeWorkers) {
		t.Helper()
		if len(fw.decided) != 1 || !strings.Contains(fw.decided[0], "allow=true") {
			t.Fatalf("decided = %v", fw.decided)
		}
	}
	t.Run("open, then said again", func(t *testing.T) {
		r, fw, _ := twoJobs(t, Config{})
		yes(r, t, "")
		refused(t, r, fw, "Pizza tonight?")
		yes(r, t, "")
		allowed(t, fw)
	})
	t.Run("before the note arrived", func(t *testing.T) {
		r, fw, _ := twoJobs(t, Config{})
		r.mu.Lock()
		r.unshown = true
		r.mu.Unlock()
		yes(r, t, "")
		notes := len(r.Notes())
		yes(r, t, "")
		refused(t, r, fw, "Pizza tonight?")
		if n := len(r.Notes()); n != notes {
			t.Fatalf("%d notes, want one", n-notes+1)
		}
		r.sup.Shown(last(r).ID)
		yes(r, t, "")
		allowed(t, fw)
	})
	t.Run("a reply to the note", func(t *testing.T) {
		r, fw, _ := twoJobs(t, Config{})
		yes(r, t, "")
		yes(r, t, last(r).ID)
		allowed(t, fw)
	})
	t.Run("a reply to the question", func(t *testing.T) {
		r, fw, _ := twoJobs(t, Config{})
		yes(r, t, r.session(t, "J1").Question.Note)
		allowed(t, fw)
	})
	t.Run("open, but shown more than an hour ago", func(t *testing.T) {
		for _, wait := range []time.Duration{time.Hour - time.Second, time.Hour} { // the yes comes a second later
			r, fw, _ := twoJobs(t, Config{AskWait: map[string]time.Duration{"high": 24 * time.Hour}})
			r.sup.mu.Lock()
			shown := r.sup.sessions["J2"].question.Shown
			r.sup.mu.Unlock()
			r.clock.Advance(shown.Add(wait).Sub(r.clock.Now()))
			yes(r, t, "")
			if wait == time.Hour {
				allowed(t, fw)
			} else {
				refused(t, r, fw, "Pizza tonight?")
			}
		}
	})
	t.Run("shown long ago, reminded of since", func(t *testing.T) {
		r, fw, _ := twoJobs(t, Config{AskWait: map[string]time.Duration{"high": 24 * time.Hour}})
		r.clock.Advance(2 * time.Hour)
		r.sup.mu.Lock()
		r.sup.sessions["J2"].question.Reminders = []string{"note-again"}
		r.sup.mu.Unlock()
		r.sup.Shown("note-again")
		yes(r, t, "")
		refused(t, r, fw, "Pizza tonight?")
	})
	t.Run("another job asks after the note", func(t *testing.T) {
		r, fw, _ := twoJobs(t, Config{})
		yes(r, t, "")
		r.on("book a table", func(_ *testing.T, n int, _ string, call callFunc) {
			if n == 1 {
				askOperator(call, "For how many?", "high")
			}
		})
		r.clock.Advance(time.Second)
		book := said(r, "book a table")
		book.Thread, book.New = "J3", true
		r.task(t, book)
		yes(r, t, "")
		refused(t, r, fw, "For how many?")
		yes(r, t, "")
		allowed(t, fw)
	})
	t.Run("answered by later words while it waited", func(t *testing.T) {
		r, fw, _ := twoJobs(t, Config{})
		r.clock.Advance(time.Second)
		waited := said(r, "yes")
		r.clock.Advance(time.Second)
		no := said(r, "no pizza")
		no.Thread = "J2"
		r.task(t, no)
		if r.session(t, "J2").Question != nil {
			t.Fatal("still open")
		}
		r.task(t, waited)
		refused(t, r, fw, "Pizza tonight?")
	})
	t.Run("the note was not delivered", func(t *testing.T) {
		r, fw, _ := twoJobs(t, Config{})
		yes(r, t, "")
		first := last(r).ID
		r.sup.Unshown(first)
		yes(r, t, "")
		refused(t, r, fw, "Pizza tonight?")
		if last(r).ID == first {
			t.Fatal("they were not asked again")
		}
		yes(r, t, "")
		allowed(t, fw)
	})
	t.Run("given to both", func(t *testing.T) {
		r, fw, _ := twoJobs(t, Config{})
		r.clock.Advance(time.Second)
		for _, thread := range []string{"J2", "J1"} {
			w := said(r, "yes")
			w.Thread, w.Re = thread, "tg-9"
			r.task(t, w)
		}
		refused(t, r, fw, "Pizza tonight?")
	})
	// J2's question runs out; J1's waits longer.
	ranOut := func(t *testing.T, cfg Config, wait time.Duration) (*rig, *fakeWorkers) {
		t.Helper()
		r, fw, _ := twoJobs(t, cfg)
		r.sup.mu.Lock()
		r.sup.sessions["J1"].question.Expires = t0.Add(24 * time.Hour)
		r.sup.mu.Unlock()
		r.advance(t, 10*time.Minute)
		if r.session(t, "J2").Question != nil {
			t.Fatal("still open")
		}
		r.advance(t, wait)
		return r, fw
	}
	t.Run("ran out", func(t *testing.T) {
		r, fw := ranOut(t, Config{}, 30*time.Minute)
		yes(r, t, "")
		refused(t, r, fw, "Pizza tonight?")
	})
	t.Run("ran out long ago", func(t *testing.T) {
		r, fw := ranOut(t, Config{}, time.Hour+time.Second)
		yes(r, t, "")
		allowed(t, fw)
	})
	t.Run("ran out, and they wrote since", func(t *testing.T) {
		r, fw := ranOut(t, Config{}, time.Minute)
		w := said(r, "no pizza")
		w.Thread = "J2"
		r.task(t, w)
		yes(r, t, "")
		allowed(t, fw)
	})
}

// TestReplyAfterARefusedSend: a question whose send was refused is answered by a
// reply to it or to a note of wisp's that names it, and by plain words once such
// a note has arrived in a known place.
func TestReplyAfterARefusedSend(t *testing.T) {
	yes := func(t *testing.T, r *rig, replyTo string) {
		t.Helper()
		r.clock.Advance(time.Second)
		w := said(r, "yes")
		w.ReplyTo = replyTo
		r.task(t, w)
	}
	for _, tc := range []struct {
		name  string
		reply func(question, note string) string
		mark  func(s *Supervisor, note string)
		want  bool
	}{
		{"plain words", func(_, _ string) string { return "" }, nil, false},
		{"a reply to the question", func(q, _ string) string { return q }, nil, true},
		{"a reply to the note", func(_, n string) string { return n }, nil, true},
		{"a reply to something else", func(_, _ string) string { return "tg-1" }, nil, false},
		{"plain words, the note passed on", func(_, _ string) string { return "" }, func(s *Supervisor, n string) { s.Shown(n) }, false},
		{"plain words, the note arrived", func(_, _ string) string { return "" }, func(s *Supervisor, n string) { s.Seen("telegram_chat", n) }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, fw, _ := twoJobs(t, Config{})
			r.mu.Lock()
			r.unshown = true
			r.mu.Unlock()
			yes(t, r, "")
			n := r.Notes()
			note, question := n[len(n)-1].ID, r.session(t, "J1").Question.Note
			r.sup.Unshown(question)
			if tc.mark != nil {
				tc.mark(r.sup, note)
			}
			yes(t, r, tc.reply(question, note))
			if got := len(fw.decided) == 1; got != tc.want {
				t.Fatalf("decided = %v", fw.decided)
			}
		})
	}
}

// TestSeenAgain: a question reported once more where it was seen, as after a
// restart, is not in the way for another hour. One that arrives there once more
// was told again, and is.
func TestSeenAgain(t *testing.T) {
	for name, tc := range map[string]struct {
		again   func(s *Supervisor, source string, notes ...string)
		allowed bool
	}{
		"reported": {(*Supervisor).Reported, true},
		"arrived":  {(*Supervisor).Seen, false},
	} {
		t.Run(name, func(t *testing.T) {
			r, fw, _ := twoJobs(t, Config{
				ByPlace: func(context.Context) (bool, error) { return true, nil },
				AskWait: map[string]time.Duration{"high": 24 * time.Hour},
			})
			for _, j := range []string{"J1", "J2"} {
				r.sup.Seen("ios", r.session(t, j).Question.Note)
			}
			r.clock.Advance(5 * time.Hour)
			tc.again(r.sup, "ios", r.session(t, "J2").Question.Note)
			r.clock.Advance(time.Second)
			w := said(r, "yes")
			w.Source = "ios"
			r.task(t, w)
			if got := len(fw.decided) == 1; got != tc.allowed {
				t.Fatalf("decided = %v, notes = %+v", fw.decided, r.Notes())
			}
		})
	}
}

// TestWhichQuestionElsewhere: when the note that asks which question they meant
// arrives in another place than their words, it is written once more for theirs.
func TestWhichQuestionElsewhere(t *testing.T) {
	r, fw, _ := twoJobs(t, Config{ByPlace: func(context.Context) (bool, error) { return true, nil }})
	for _, j := range []string{"J1", "J2"} {
		r.sup.Seen("web_chat", r.session(t, j).Question.Note)
	}
	yes := func(wantNew bool) string {
		t.Helper()
		before := len(r.Notes())
		r.clock.Advance(time.Second)
		w := said(r, "yes")
		w.Source = "web_chat"
		r.task(t, w)
		n := r.Notes()
		if len(fw.decided) != 0 || (len(n) > before) != wantNew || !strings.Contains(n[len(n)-1].Text, "another question: Pizza tonight?") {
			t.Fatalf("decided = %v, %d new notes, last = %+v", fw.decided, len(n)-before, n[len(n)-1])
		}
		return n[len(n)-1].ID
	}
	first := yes(true)
	yes(false) // it is on its way
	r.sup.Seen("telegram_chat", first)
	second := yes(true)
	yes(false)
	r.sup.Seen("web_chat", second)
	r.clock.Advance(time.Second)
	w := said(r, "yes")
	w.Source = "web_chat"
	r.task(t, w)
	if len(fw.decided) != 1 {
		t.Fatalf("decided = %v", fw.decided)
	}
}

// TestRivalByPlace: while questions count by place, another job's question that
// never arrived where they write is neither named there nor in the way, open or
// run out.
func TestRivalByPlace(t *testing.T) {
	for _, tc := range []struct {
		name      string
		there     bool // it arrived on Telegram too
		out       bool // it ran out
		forgotten bool // by a restart: where it arrived isn't known
		want      string
	}{
		{"open in the app", false, false, false, ""},
		{"open in both", true, false, false, "Pizza tonight?"},
		{"ran out in the app", false, true, false, ""},
		{"ran out in both", true, true, false, "Pizza tonight?"},
		{"ran out before a restart", false, true, true, "another job that ran out"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, fw, _ := twoJobs(t, Config{ByPlace: func(context.Context) (bool, error) { return true, nil }})
			r.sup.mu.Lock()
			r.sup.sessions["J1"].question.Expires = t0.Add(24 * time.Hour)
			r.sup.mu.Unlock()
			r.sup.Seen("ios", r.session(t, "J2").Question.Note)
			if tc.there {
				r.sup.Seen("telegram_chat", r.session(t, "J2").Question.Note)
			}
			r.sup.Seen("telegram_chat", r.session(t, "J1").Question.Note)
			if tc.out {
				r.advance(t, 10*time.Minute)
			}
			if tc.forgotten {
				r.sup.mu.Lock()
				r.sup.sessions["J2"].ranOut.q, r.sup.sessions["J2"].closed = nil, nil
				r.sup.mu.Unlock()
			}
			r.clock.Advance(time.Second)
			w := said(r, "yes")
			w.Source = "telegram_chat"
			r.task(t, w)
			n := r.Notes()
			text := n[len(n)-1].Text
			if (tc.want == "") != (len(fw.decided) == 1) || tc.want != "" && !strings.Contains(text, tc.want) || tc.want != "Pizza tonight?" && strings.Contains(text, "meant for another question: Pizza") {
				t.Fatalf("decided = %v, last note = %q", fw.decided, text)
			}
		})
	}
}

// TestRanOutIsSaved: a question that ran out is still known after a restart.
func TestRanOutIsSaved(t *testing.T) {
	st := &memStore{m: map[string]SessionView{}}
	r := newRig(t, Config{Store: st})
	r.on("order food", func(_ *testing.T, n int, _ string, call callFunc) {
		if n == 1 {
			askOperator(call, "Pizza tonight?", "high")
		} else {
			say(call, "No pizza then.")
		}
	})
	r.task(t, front.Task{Thread: "J1", New: true, Text: "order food"})
	r.advance(t, 10*time.Minute)
	if err := r.sup.Close(); err != nil {
		t.Fatal(err)
	}
	again := newRigAt(t, Config{Store: st}, &fakeEngine{t: t, scripts: map[string]script{}, turns: map[string][]string{}}, r.clock.Now())
	again.sup.mu.Lock()
	defer again.sup.mu.Unlock()
	if q := again.sup.rival(nil, Wake{Said: "yes", At: r.clock.Now()}); q != "Pizza tonight?" {
		t.Fatalf("rival = %q", q)
	}
}

// TestMistimedAnswer: words written before the question arrived leave it open,
// and the operator is told once to say it again.
func TestMistimedAnswer(t *testing.T) {
	var allow []string
	r, fw := deployRig(t, Config{}, func(text string, call callFunc) {
		if strings.Contains(text, "request p1") {
			askAbout(call, "Deploy it now?", "p1")
			return
		}
		allow = append(allow, allowPerm(call, "p1"))
	})
	early := said(r, "yes")
	r.clock.Advance(time.Second)
	fw.ask("w-1", perm(r, "p1"))
	r.quiet(t)
	for range 2 {
		r.task(t, early)
	}
	n := r.Notes()
	if len(n) != 3 || !strings.Contains(n[2].Text, "before the question arrived") || !strings.Contains(n[2].Text, "If that was your answer, say it again") || len(fw.decided) != 0 {
		t.Fatalf("notes = %+v, decided = %v", n, fw.decided)
	}
	logged := 0
	for _, it := range r.of("brain.problem") {
		if e, _ := data(t, it)["error"].(string); strings.Contains(e, "don't answer the open question") {
			logged++
		}
	}
	if logged != 1 {
		t.Errorf("logged %d times", logged)
	}
	r.answer(t, "yes")
	if len(fw.decided) != 1 {
		t.Fatalf("decided = %v, allow = %q", fw.decided, allow)
	}
}

// TestNotTheirOwnWords: a forwarded message and one that somebody else wrote in
// the operator's chat allow nothing and take a standing yes back; the question
// stays open for the operator's own words.
func TestNotTheirOwnWords(t *testing.T) {
	for name, tc := range map[string]struct {
		mark func(*front.Task)
		told bool // the operator hears of it
		say  string
	}{
		"forwarded":      {func(w *front.Task) { w.Forwarded = true }, false, forwardedNotice},
		"someone else's": {func(w *front.Task) { w.ByOther = true }, true, refusedNotice},
	} {
		for _, byReply := range []bool{false, true} {
			t.Run(name+map[bool]string{false: "", true: ", as a reply"}[byReply], func(t *testing.T) {
				var env []string
				decide := true
				r, fw := deployRig(t, Config{}, func(text string, call callFunc) {
					if strings.Contains(text, "request p1") {
						askAbout(call, "Deploy it now?", "p1")
						return
					}
					env = append(env, text)
					if decide {
						allowPerm(call, "p1")
					}
				})
				fw.ask("w-1", perm(r, "p1"))
				r.quiet(t)
				words := func() {
					r.clock.Advance(time.Second)
					w := said(r, "yes")
					if q := r.session(t, "J1").Question; byReply && q != nil {
						w.ReplyTo = q.Note
					}
					tc.mark(&w)
					r.task(t, w)
				}
				words()
				words()
				notes := 2 // "On it." and the question
				if tc.told {
					notes++
				}
				if len(fw.decided) != 0 || r.session(t, "J1").Question == nil || len(r.Notes()) != notes || !strings.Contains(env[0], tc.say) {
					t.Fatalf("decided = %v, notes = %+v, envelope = %q", fw.decided, r.Notes(), env[0])
				}
				// The web chat has no replies: linking the account is what helps there.
				if n := r.Notes(); tc.told && !strings.Contains(n[len(n)-1].Text, "Accounts page") {
					t.Errorf("they were told %q", n[len(n)-1].Text)
				}
				r.answer(t, "yes")
				if len(fw.decided) != 1 {
					t.Fatalf("their own yes: decided = %v", fw.decided)
				}
			})
		}
	}
	// A plain question: someone else's words may steer the work, as before;
	// forwarded ones answer nothing.
	for _, other := range []bool{false, true} {
		r := newRig(t, Config{})
		r.on("order food", func(_ *testing.T, n int, _ string, call callFunc) {
			if n == 1 {
				askOperator(call, "Pizza tonight?", "high")
			} else {
				say(call, "Noted.")
			}
		})
		r.task(t, front.Task{Thread: "J1", New: true, Text: "order food"})
		r.clock.Advance(time.Second)
		w := said(r, "yes")
		w.Forwarded, w.ByOther = !other, other
		r.task(t, w)
		if open := r.session(t, "J1").Question != nil; open == other {
			t.Errorf("by other = %v: open = %v", other, open)
		}
	}
}

// TestAlwaysNeedsTheQuestion: "always" is taken only for the answer to a
// question that said so.
func TestAlwaysNeedsTheQuestion(t *testing.T) {
	var out string
	r, fw := deployRig(t, Config{}, func(text string, call callFunc) {
		if strings.Contains(text, "request p1") {
			askAbout(call, "Deploy it now?", "p1")
			return
		}
		out = call("brain", "decide_permission", map[string]any{"worker": "w-1", "permission": "p1", "allow": true, "always": true})
	})
	fw.ask("w-1", perm(r, "p1"))
	r.quiet(t)
	r.answer(t, "yes, always")
	if len(fw.decided) != 1 || fw.decided[0] != "w-1/p1 allow=true always=false" || !strings.Contains(out, "was not taken") {
		t.Fatalf("decided = %v, out = %q", fw.decided, out)
	}
}

// TestUndeliveredQuestion: a question whose delivery failed was not shown, so
// words written after it don't answer it; one that arrived elsewhere was.
func TestUndeliveredQuestion(t *testing.T) {
	for _, arrived := range []bool{false, true} {
		r, fw := deployRig(t, Config{}, func(text string, call callFunc) {
			if strings.Contains(text, "request p1") {
				askAbout(call, "Deploy it now?", "p1")
				return
			}
			allowPerm(call, "p1")
		})
		fw.ask("w-1", perm(r, "p1"))
		r.quiet(t)
		note := r.session(t, "J1").Question.Note
		if arrived {
			r.sup.Seen("web_chat", note)
		}
		r.sup.Unshown(note)
		r.answer(t, "yes")
		if allowed := len(fw.decided) == 1; allowed != arrived {
			t.Errorf("arrived = %v: decided = %v", arrived, fw.decided)
		}
	}
}

// TestStuckKeepsTheQuestion: the note of an open question is not withdrawn, or
// the operator would never see it.
func TestStuckKeepsTheQuestion(t *testing.T) {
	r := newRig(t, Config{Workers: newFakeWorkers()})
	r.eng.answers = map[string]string{"<problem>": "Ask them."}
	r.sup.mu.Lock()
	ss := r.sup.newSession("J1", "tell Tom", OriginFront, "")
	ss.question = &Question{Text: "Shall I?", Note: "n-ask"}
	ss.outbox = []front.Note{{ID: "n-tell", Kind: front.NoteTell}, {ID: "n-ask", Kind: front.NoteAsk}, {ID: "n-open", Kind: front.NoteTell, Reminds: "n-ask"}}
	ss.notes = 3
	r.sup.mu.Unlock()
	if _, err := (&tools{s: r.sup, ss: ss}).stuck(t.Context(), stuckIn{Problem: "it fails"}); err != nil {
		t.Fatal(err)
	}
	if len(ss.outbox) != 2 || ss.outbox[0].ID != "n-ask" || ss.outbox[1].ID != "n-open" || ss.notes != 2 {
		t.Fatalf("outbox = %+v, notes = %d", ss.outbox, ss.notes)
	}
}
