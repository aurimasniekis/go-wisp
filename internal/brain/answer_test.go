package brain

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/worker"
)

// said is a task on J1 that carries the operator's words, written now.
func said(r *rig, text string) front.Task {
	return front.Task{Thread: "J1", Text: text, Said: text, At: r.clock.Now()}
}

// askAbout asks a question about w-1's requests.
func askAbout(call callFunc, question string, permissions ...string) string {
	names := make([]string, len(permissions))
	for i, p := range permissions {
		names[i] = "w-1/" + p
	}
	return call("brain", "ask", map[string]any{"question": question, "urgency": "high", "permissions": names})
}

const (
	allowedOnce = "Allowed once."
	needsAnswer = "needs the operator's answer"
)

// deployRig is a job whose worker w-1 runs; turn is run for each later turn.
func deployRig(t *testing.T, cfg Config, turn func(text string, call callFunc)) (*rig, *fakeWorkers) {
	t.Helper()
	fw := newFakeWorkers()
	cfg.Workers = fw
	r := newRig(t, cfg)
	r.on("deploy the site", func(_ *testing.T, n int, text string, call callFunc) {
		if n == 1 {
			call("brain", "start_worker", map[string]any{"goal": "Deploy the site."})
			call("brain", "note", map[string]any{"kind": "tell", "text": "On it."})
			return
		}
		turn(text, call)
	})
	task := said(r, "deploy the site")
	task.New = true
	r.task(t, task)
	r.clock.Advance(time.Second)
	return r, fw
}

// answer lets a second pass and gives the operator's words, written then.
func (r *rig) answer(t *testing.T, text string) {
	t.Helper()
	r.clock.Advance(time.Second)
	r.task(t, said(r, text))
}

// TestAnswerOnlyForTheNamed: the answer allows only the requests the question
// named; the others stay to be asked about, and their time stands still.
func TestAnswerOnlyForTheNamed(t *testing.T) {
	var got map[string]string
	var env, asked string
	r, fw := deployRig(t, Config{}, func(text string, call callFunc) {
		switch {
		case strings.Contains(text, ">yes<"):
			env = text
			got = map[string]string{"p1": allowPerm(call, "p1"), "p2": allowPerm(call, "p2")}
		case strings.Contains(text, "request p2"):
			asked = askAbout(call, "It wants to run the tests. Go ahead?", "p1")
		}
	})
	r.sup.Batch(func() {
		fw.ask("w-1", perm(r, "p1"))
		fw.ask("w-1", perm(r, "p2"))
	})
	r.quiet(t)
	if strings.HasPrefix(asked, "ERROR") || !strings.Contains(asked, "w-1/p2") {
		t.Errorf("ask does not say what it leaves out: %q", asked)
	}
	if fw.busy("w-1", "p1") || !fw.busy("w-1", "p2") {
		t.Errorf("the time stands still: p1 %v, p2 %v; want false, true", fw.busy("w-1", "p1"), fw.busy("w-1", "p2"))
	}
	r.answer(t, "yes")
	if got["p1"] != allowedOnce {
		t.Errorf("the named request = %q", got["p1"])
	}
	if !strings.Contains(got["p2"], needsAnswer) || !strings.Contains(got["p2"], `"w-1/p2"`) || len(fw.decided) != 1 {
		t.Errorf("the other = %q, decided = %v", got["p2"], fw.decided)
	}
	if !strings.Contains(env, `<permission worker="w-1" request="p2">`) || strings.Contains(env, `request="p1"`) {
		t.Errorf("the turn with the answer: %s", env)
	}
}

// TestAnswerToAnotherQuestion: a yes to a question that names no request
// allows none, not even one that was answered with other words before.
func TestAnswerToAnotherQuestion(t *testing.T) {
	var got []string
	r, fw := deployRig(t, Config{}, func(text string, call callFunc) {
		switch {
		case strings.Contains(text, "request p1"):
			askOperator(call, "Shall I tell Tom about it?", "high")
		case strings.Contains(text, ">yes, Tom<"):
			got = append(got, allowPerm(call, "p1"))
			askAbout(call, "It wants to deploy. Go ahead?", "p1")
		case strings.Contains(text, ">who else knows<"):
			askOperator(call, "Only Tom. Shall I tell Ann too?", "high")
		case strings.Contains(text, ">yes, Ann<"):
			got = append(got, allowPerm(call, "p1"))
		}
	})
	fw.ask("w-1", perm(r, "p1"))
	r.quiet(t)
	r.answer(t, "yes, Tom")
	r.answer(t, "who else knows")
	r.answer(t, "yes, Ann")
	if len(got) != 2 || !strings.Contains(got[0], needsAnswer) || !strings.Contains(got[1], needsAnswer) || len(fw.decided) != 0 {
		t.Fatalf("allow = %q, decided = %v", got, fw.decided)
	}
}

// TestAskNamesUnknownRequest: a name that is no pending request is refused,
// and nothing is asked.
func TestAskNamesUnknownRequest(t *testing.T) {
	out := map[string]string{}
	r, fw := deployRig(t, Config{}, func(text string, call callFunc) {
		for _, name := range []string{"p1", "w-1/p9", "w-2/p1", ""} {
			out[name] = call("brain", "ask", map[string]any{"question": "Go ahead?", "permissions": []string{name}})
		}
	})
	fw.ask("w-1", perm(r, "p1"))
	r.quiet(t)
	for name, got := range out {
		if !strings.HasPrefix(got, "ERROR") || !strings.Contains(got, "w-1/p1") {
			t.Errorf("%q = %q, want an error that names what waits", name, got)
		}
	}
	if len(out) != 4 || r.session(t, "J1").Question != nil {
		t.Errorf("asked: %+v", r.session(t, "J1").Question)
	}
}

// TestLateAnswer: after a question was given up, the operator's first words
// may answer that one. They allow no request; asked once more, the next do.
func TestLateAnswer(t *testing.T) {
	type step = func(t *testing.T, r *rig)
	say := func(text string) step { return func(t *testing.T, r *rig) { r.answer(t, text) } }
	for _, tc := range []struct {
		name string
		// before is how many questions are given up in a row, the last of
		// which is followed at once by the one about the request.
		before int
		late   step
	}{
		{"one", 1, say("yes")},
		{"several in a row", 3, say("yes")},
		{"several messages", 1, func(t *testing.T, r *rig) {
			r.clock.Advance(time.Second)
			r.sup.Batch(func() {
				r.give(t, said(r, "yes"))
				r.clock.Advance(time.Second)
				r.give(t, said(r, "yes, tell Tom"))
			})
			r.quiet(t)
		}},
		// Written before the question about the request, brought after it: that
		// one stays open, and the rest of the late words still don't count.
		{"on their way", 1, func(t *testing.T, r *rig) {
			early := said(r, "yes")
			early.At = early.At.Add(-time.Second)
			r.task(t, early)
			if q := r.session(t, "J1").Question; q == nil || !strings.Contains(q.Text, "deploy") {
				t.Errorf("the question about the request is closed by words written before it: %+v", q)
			}
			r.answer(t, "yes")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			given := 0
			var allow, envs []string
			r, fw := deployRig(t, Config{}, func(text string, call callFunc) {
				if strings.Contains(text, "No answer by") {
					given++
				}
				switch {
				case given < tc.before:
					askOperator(call, "Shall I tell Tom?", "high")
				case strings.Contains(text, "No answer by"):
					askAbout(call, "It wants to deploy. Go ahead?", "p1")
				default:
					allow, envs = append(allow, allowPerm(call, "p1")), append(envs, text)
					if strings.HasPrefix(allow[len(allow)-1], "ERROR") {
						askAbout(call, "It wants to deploy. Go ahead?", "p1") // refused while it is still open
					}
				}
			})
			fw.ask("w-1", perm(r, "p1"))
			r.quiet(t)
			for range tc.before {
				r.advance(t, 11*time.Minute)
			}
			tc.late(t, r)
			if len(allow) == 0 || len(fw.decided) != 0 {
				t.Fatalf("late words: %q, decided = %v", allow, fw.decided)
			}
			last := allow[len(allow)-1]
			if !strings.Contains(last, needsAnswer) || !strings.Contains(last, "given up") {
				t.Errorf("the refusal does not say why: %q", last)
			}
			if env := envs[len(envs)-1]; !strings.Contains(env, `<permission worker="w-1" request="p1">`) || !strings.Contains(env, "given up") {
				t.Errorf("the turn with the late words: %s", env)
			}
			r.answer(t, "yes")
			if got := allow[len(allow)-1]; got != allowedOnce {
				t.Errorf("asked once more: %q", got)
			}
		})
	}
}

// TestLateAnswerAfterRestart: a restart does not forget that a question was
// given up, nor when the operator was shown the one that is open.
func TestLateAnswerAfterRestart(t *testing.T) {
	t.Run("given up", func(t *testing.T) { lateAnswerAfterRestart(t, false, false) })
	t.Run("open", func(t *testing.T) { lateAnswerAfterRestart(t, true, false) })
	// A stop cut its telling: it is closed, then told again.
	t.Run("closed before it was shown", func(t *testing.T) { lateAnswerAfterRestart(t, true, true) })
}

func lateAnswerAfterRestart(t *testing.T, open, unseen bool) {
	t.Helper()
	st := &memStore{m: map[string]SessionView{}}
	r, _ := deployRig(t, Config{Store: st}, func(text string, call callFunc) {
		if strings.Contains(text, "ask him") {
			askOperator(call, "Shall I tell Tom?", "high")
		}
	})
	r.mu.Lock()
	r.unshown = open
	r.mu.Unlock()
	r.answer(t, "ask him")
	r.clock.Advance(time.Second)
	early := said(r, "make it blue") // after it was asked, before they were shown it
	note := r.session(t, "J1").Question.Note
	if r.clock.Advance(time.Second); unseen {
		// Never passed on before the restart.
	} else if open {
		r.sup.Shown(r.session(t, "J1").Question.Note)
	} else {
		r.advance(t, 11*time.Minute)
	}
	if err := r.sup.Close(); err != nil {
		t.Fatal(err)
	}
	// As it is stored: JSON.
	b, err := json.Marshal(st.get("J1"))
	if err != nil {
		t.Fatal(err)
	}
	var v SessionView
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	st.m["J1"] = v

	fw := newFakeWorkers()
	var allow []string
	r2 := newRig(t, Config{Store: st, Workers: fw})
	r2.clock.Advance(time.Hour)
	r2.on("deploy the site", func(_ *testing.T, _ int, text string, call callFunc) {
		switch {
		case strings.Contains(text, "a new worker"):
			call("brain", "start_worker", map[string]any{"goal": "Deploy the site."})
		case strings.Contains(text, "request p1"):
			askAbout(call, "It wants to deploy. Go ahead?", "p1")
		case strings.Contains(text, ">yes<"):
			allow = append(allow, allowPerm(call, "p1"))
			if len(allow) == 1 {
				askAbout(call, "It wants to deploy. Go ahead?", "p1")
			}
		}
	})
	r2.quiet(t)
	if open {
		r2.task(t, early) // closes it, and doesn't answer it
	}
	if unseen {
		r2.sup.Shown(note) // told again
	}
	if err := r2.sup.Wake(Wake{Thread: "J1", Text: "a new worker"}); err != nil {
		t.Fatal(err)
	}
	r2.quiet(t)
	fw.ask("w-1", perm(r2, "p1"))
	r2.quiet(t)
	r2.answer(t, "yes")
	r2.answer(t, "yes")
	if len(allow) != 2 || !strings.Contains(allow[0], needsAnswer) || allow[1] != allowedOnce {
		t.Fatalf("allow = %q", allow)
	}
}

// TestOldQuestionToldAfterRestart: a question that was closed before the
// Front passed it on is told again after a restart, beside a newer one about a
// request. "yes" may answer either, so it allows nothing.
func TestOldQuestionToldAfterRestart(t *testing.T) {
	st := &memStore{m: map[string]SessionView{}}
	r, _ := deployRig(t, Config{Store: st}, func(text string, call callFunc) {
		if strings.Contains(text, "ask him") {
			askOperator(call, "Shall I tell Tom?", "high")
		}
	})
	r.mu.Lock()
	r.unshown = true
	r.mu.Unlock()
	r.answer(t, "ask him")
	note := r.session(t, "J1").Question.Note
	r.advance(t, 11*time.Minute) // given up, never passed on
	r.answer(t, "what is up")    // their words after that
	if err := r.sup.Close(); err != nil {
		t.Fatal(err)
	}
	// As it is stored: JSON.
	b, err := json.Marshal(st.get("J1"))
	if err != nil {
		t.Fatal(err)
	}
	var v SessionView
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	st.m["J1"] = v

	fw := newFakeWorkers()
	var allow []string
	r2 := newRig(t, Config{Store: st, Workers: fw})
	r2.clock.Advance(time.Hour)
	r2.on("deploy the site", func(_ *testing.T, _ int, text string, call callFunc) {
		switch {
		case strings.Contains(text, "a new worker"):
			call("brain", "start_worker", map[string]any{"goal": "Deploy the site."})
		case strings.Contains(text, "request p1"):
			askAbout(call, "It wants to deploy. Go ahead?", "p1")
		case strings.Contains(text, ">yes<"):
			allow = append(allow, allowPerm(call, "p1"))
			if len(allow) == 1 {
				askAbout(call, "It wants to deploy. Go ahead?", "p1")
			}
		}
	})
	r2.quiet(t)
	if err := r2.sup.Wake(Wake{Thread: "J1", Text: "a new worker"}); err != nil {
		t.Fatal(err)
	}
	r2.quiet(t)
	fw.ask("w-1", perm(r2, "p1"))
	r2.quiet(t)
	r2.sup.Shown(note) // the old question, told now
	r2.answer(t, "yes")
	r2.answer(t, "yes")
	if len(allow) != 2 || !strings.Contains(allow[0], needsAnswer) || allow[1] != allowedOnce {
		t.Fatalf("allow = %q", allow)
	}
}

// TestAnswerMustBeTheirs: only words the operator wrote after the question
// answer it. Others leave it open, so it is not asked again.
func TestAnswerMustBeTheirs(t *testing.T) {
	for _, tc := range []struct {
		name string
		give func(t *testing.T, r *rig, before time.Time)
	}{
		{"written before, brought after", func(t *testing.T, r *rig, before time.Time) {
			r.task(t, front.Task{Thread: "J1", Text: "yes go ahead", Said: "yes go ahead", At: before})
		}},
		{"written in the same moment", func(t *testing.T, r *rig, _ time.Time) {
			r.task(t, front.Task{Thread: "J1", Text: "yes go ahead", Said: "yes go ahead", At: r.session(t, "J1").Question.Asked})
		}},
		{"the Front's own", func(t *testing.T, r *rig, _ time.Time) {
			r.task(t, front.Task{Thread: "J1", Text: "yes go ahead"})
		}},
		{"an outside system's", func(t *testing.T, r *rig, _ time.Time) {
			if err := r.sup.Wake(Wake{Thread: "J1", Text: "yes go ahead", Said: "yes go ahead"}); err != nil {
				t.Fatal(err)
			}
			r.quiet(t)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var allow []string
			var env string
			r, fw := deployRig(t, Config{}, func(text string, call callFunc) {
				if strings.Contains(text, "request p1") {
					askAbout(call, "It wants to deploy. Go ahead?", "p1")
					return
				}
				env = text
				allow = append(allow, allowPerm(call, "p1"))
			})
			before := r.clock.Now()
			r.clock.Advance(time.Second)
			fw.ask("w-1", perm(r, "p1"))
			r.quiet(t)
			r.clock.Advance(time.Second)
			tc.give(t, r, before)
			if len(allow) != 1 || !strings.Contains(allow[0], needsAnswer) || !strings.Contains(allow[0], "don't ask again") {
				t.Fatalf("allow = %q", allow)
			}
			if q := r.session(t, "J1").Question; q == nil || !strings.Contains(env, `<asking permissions="w-1/p1"`) {
				t.Errorf("the question is no longer open: %+v\n%s", q, env)
			}
			r.answer(t, "yes")
			if len(allow) != 2 || allow[1] != allowedOnce {
				t.Errorf("the operator's own answer = %q", allow)
			}
		})
	}
}

// TestAnswerBeforeTheyWereAsked: words the operator wrote before the Front
// passed the question on don't answer it, though the session had asked.
func TestAnswerBeforeTheyWereAsked(t *testing.T) {
	var allow []string
	r, fw := deployRig(t, Config{}, func(text string, call callFunc) {
		if strings.Contains(text, "request p1") {
			askAbout(call, "It wants to deploy. Go ahead?", "p1")
			return
		}
		allow = append(allow, allowPerm(call, "p1"))
	})
	r.mu.Lock()
	r.unshown = true
	r.mu.Unlock()
	fw.ask("w-1", perm(r, "p1"))
	r.quiet(t)
	r.answer(t, "yes")
	early := said(r, "yes, that one")
	r.clock.Advance(time.Second)
	r.sup.Shown(r.session(t, "J1").Question.Note)
	r.task(t, early) // brought after it was shown, written before
	r.answer(t, "yes")
	if len(allow) != 3 || !strings.Contains(allow[0], needsAnswer) || !strings.Contains(allow[1], needsAnswer) || allow[2] != allowedOnce {
		t.Fatalf("allow = %q", allow)
	}
}

// TestAnswerWhileTheTurnRuns: words that arrive while a turn runs that then
// asks about a request were written before that question.
func TestAnswerWhileTheTurnRuns(t *testing.T) {
	var r *rig
	var allow []string
	r, fw := deployRig(t, Config{}, func(text string, call callFunc) {
		if strings.Contains(text, "request p1") {
			r.give(t, said(r, "yes"))
			r.clock.Advance(time.Second)
			askAbout(call, "It wants to deploy. Go ahead?", "p1")
			return
		}
		allow = append(allow, allowPerm(call, "p1"))
	})
	fw.ask("w-1", perm(r, "p1"))
	r.quiet(t)
	r.answer(t, "yes")
	if len(allow) != 2 || !strings.Contains(allow[0], needsAnswer) || allow[1] != allowedOnce {
		t.Fatalf("allow = %q", allow)
	}
}

// TestGivenUpPermissionQuestion: a question about a request that nobody
// answered is not put on the list to be asked again, which would ask the
// operator without end; the session is told to deny the request.
func TestGivenUpPermissionQuestion(t *testing.T) {
	var env, allow string
	r, fw := deployRig(t, Config{}, func(text string, call callFunc) {
		if strings.Contains(text, "request p1") {
			askAbout(call, "It wants to deploy. Go ahead?", "p1")
			return
		}
		env, allow = text, allowPerm(call, "p1")
	})
	fw.ask("w-1", perm(r, "p1"))
	r.quiet(t)
	r.advance(t, 11*time.Minute)
	if strings.Contains(env, "<permission") || !strings.Contains(env, "decide_permission") {
		t.Errorf("the turn after it was given up: %s", env)
	}
	if !strings.Contains(allow, needsAnswer) || !strings.Contains(allow, "deny it") {
		t.Errorf("allow = %q", allow)
	}
	if fw.busy("w-1", "p1") {
		t.Error("its time stands still")
	}
}

// TestRestoreOpenQuestion: a question that was open before the update, which
// says nothing of requests, is answered as before and allows none.
func TestRestoreOpenQuestion(t *testing.T) {
	var v SessionView
	if err := json.Unmarshal([]byte(`{"thread":"J1","purpose":"deploy the site","origin":"front","started":"2026-12-14T05:00:00Z","state":"waiting",
		"question":{"text":"Go ahead?","urgency":"low","asked":"2026-12-14T05:30:00Z","expires":"2026-12-15T05:30:00Z","note":"n-1"},
		"turns":2,"notes":1,"cost_usd":0,"claude_id":"c-1","workers":["w-0"]}`), &v); err != nil {
		t.Fatal(err)
	}
	st := &memStore{m: map[string]SessionView{"J1": v}}
	fw := newFakeWorkers()
	r := newRig(t, Config{Store: st, Workers: fw})
	r.quiet(t)
	if q := r.session(t, "J1").Question; q == nil || q.Text != "Go ahead?" {
		t.Fatalf("question = %+v", q)
	}
	var allow []string
	r.on("deploy the site", func(_ *testing.T, _ int, text string, call callFunc) {
		switch {
		case strings.Contains(text, "a new worker"):
			call("brain", "start_worker", map[string]any{"goal": "Deploy the site."})
		case strings.Contains(text, ">yes<"):
			allow = append(allow, allowPerm(call, "p1"))
			askAbout(call, "It wants to deploy. Go ahead?", "p1")
		}
	})
	if err := r.sup.Wake(Wake{Thread: "J1", Text: "a new worker"}); err != nil {
		t.Fatal(err)
	}
	r.quiet(t)
	fw.ask("w-1", perm(r, "p1"))
	r.quiet(t)
	r.answer(t, "yes")
	r.answer(t, "yes")
	if len(allow) != 2 || !strings.Contains(allow[0], needsAnswer) || allow[1] != allowedOnce {
		t.Fatalf("allow = %q", allow)
	}
}

// TestCutWhileStopping: stopping a worker cuts its hook; the session that
// stops it is not woken about that.
func TestCutWhileStopping(t *testing.T) {
	turns := 0
	r, fw := deployRig(t, Config{}, func(text string, call callFunc) {
		turns++
		if turns == 1 {
			call("brain", "worker_stop", map[string]any{"worker": "w-1"})
			call("brain", "wake_at", map[string]any{"in_minutes": 60, "note": "look again"}) // stays open
		}
	})
	p := perm(r, "p1")
	fw.stopping = func(in worker.Info) {
		in.Pending = nil
		fw.fn(worker.Event{Kind: worker.EventDecided, Worker: in, Permission: &p, Why: "the permission hook was cut", Cut: true})
	}
	fw.ask("w-1", p)
	r.quiet(t)
	if len(fw.stopped) != 1 || turns != 1 {
		t.Fatalf("stopped = %v, %d turns: woken about the cut", fw.stopped, turns)
	}
	if it := r.of("brain.worker"); data(t, it[len(it)-2])["why"] != "the permission hook was cut" {
		t.Errorf("the cut is not in the record: %+v", it)
	}
}

// TestClosedWithoutAnswer: a plain question closed by something that can't
// answer it counts as given up: the operator's next words may be its answer.
func TestClosedWithoutAnswer(t *testing.T) {
	for _, tc := range []struct {
		name string
		by   func(before time.Time) front.Task
	}{
		{"by words written before it", func(before time.Time) front.Task {
			return front.Task{Thread: "J1", Text: "make it blue", Said: "make it blue", At: before}
		}},
		{"by the Front's own task", func(time.Time) front.Task {
			return front.Task{Thread: "J1", Text: "make it blue"}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var allow []string
			r, fw := deployRig(t, Config{}, func(text string, call callFunc) {
				switch {
				case strings.Contains(text, "request p1"):
					askOperator(call, "Shall I tell Tom?", "high")
				case strings.Contains(text, ">make it blue<"):
					askAbout(call, "It wants to deploy. Go ahead?", "p1")
				case strings.Contains(text, ">yes<"):
					allow = append(allow, allowPerm(call, "p1"))
					if len(allow) == 1 {
						askAbout(call, "It wants to deploy. Go ahead?", "p1")
					}
				}
			})
			before := r.clock.Now()
			r.clock.Advance(time.Second)
			fw.ask("w-1", perm(r, "p1"))
			r.quiet(t)
			r.clock.Advance(time.Second)
			r.task(t, tc.by(before))
			r.answer(t, "yes")
			r.answer(t, "yes")
			if len(allow) != 2 || !strings.Contains(allow[0], needsAnswer) || allow[1] != allowedOnce {
				t.Fatalf("allow = %q", allow)
			}
		})
	}
}

// TestWordsFromBeforeTheGivenUpQuestion: words written before a question that
// was given up, but brought after, are not its late answer: that may still
// come.
func TestWordsFromBeforeTheGivenUpQuestion(t *testing.T) {
	var allow []string
	r, fw := deployRig(t, Config{}, func(text string, call callFunc) {
		switch {
		case strings.Contains(text, ">ask him<"):
			askOperator(call, "Shall I tell Tom?", "high")
		case strings.Contains(text, "request p1"):
			askAbout(call, "It wants to deploy. Go ahead?", "p1")
		case strings.Contains(text, ">yes<"):
			allow = append(allow, allowPerm(call, "p1"))
			if len(allow) == 1 {
				askAbout(call, "It wants to deploy. Go ahead?", "p1")
			}
		}
	})
	early := said(r, "make it blue")
	r.answer(t, "ask him")
	r.advance(t, 11*time.Minute)
	r.task(t, early)
	fw.ask("w-1", perm(r, "p1"))
	r.quiet(t)
	r.answer(t, "yes")
	r.answer(t, "yes")
	if len(allow) != 2 || !strings.Contains(allow[0], needsAnswer) || allow[1] != allowedOnce {
		t.Fatalf("allow = %q", allow)
	}
}

// TestNoAllowWhileTheirWordsWait: a message that came during the turn may
// take the yes back, so nothing is allowed before the session has read it.
func TestNoAllowWhileTheirWordsWait(t *testing.T) {
	var r *rig
	var allow []string
	r, fw := deployRig(t, Config{}, func(text string, call callFunc) {
		switch {
		case strings.Contains(text, "request p1"):
			askAbout(call, "It wants to deploy. Go ahead?", "p1")
		case strings.Contains(text, ">yes<"):
			r.clock.Advance(time.Second)
			r.give(t, said(r, "no wait, stop"))
			allow = append(allow, allowPerm(call, "p1"))
		default:
			allow = append(allow, allowPerm(call, "p1")) // read by now: the session decides
		}
	})
	fw.ask("w-1", perm(r, "p1"))
	r.quiet(t)
	r.answer(t, "yes")
	if len(allow) != 2 || !strings.Contains(allow[0], needsAnswer) || !strings.Contains(allow[0], "newer message") || allow[1] != allowedOnce {
		t.Fatalf("allow = %q, decided = %v", allow, fw.decided)
	}
}

// TestQuestionBackAskedAgain: the operator answers a question with a question
// of their own. The session asks again, naming the same request, and their
// next yes allows it the first time. Explained in a note instead, the turn
// ends with no question open, and that yes no longer counts.
func TestQuestionBackAskedAgain(t *testing.T) {
	for _, again := range []bool{true, false} {
		t.Run(map[bool]string{true: "asked again", false: "explained in a note"}[again], func(t *testing.T) {
			var allow string
			r, fw := deployRig(t, Config{}, func(text string, call callFunc) {
				switch {
				case strings.Contains(text, ">ok, yes<"):
					allow = allowPerm(call, "p1")
				case strings.Contains(text, ">what does it do?<"):
					if again {
						askAbout(call, "It runs make deploy on the site. Go ahead?", "p1")
					} else {
						call("brain", "note", map[string]any{"kind": "tell", "text": "It runs make deploy on the site."})
					}
				case strings.Contains(text, "request p1"):
					askAbout(call, "It wants to deploy. Go ahead?", "p1")
				}
			})
			fw.ask("w-1", perm(r, "p1"))
			r.quiet(t)
			r.answer(t, "what does it do?")
			r.answer(t, "ok, yes")
			if again && allow != allowedOnce {
				t.Fatalf("allow = %q, decided = %v", allow, fw.decided)
			}
			if !again && allow == allowedOnce {
				t.Fatal("the yes allowed it, though the session had explained in a note")
			}
		})
	}
}
