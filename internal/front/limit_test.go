package front_test

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

// plan is what one session of a stall does.
type plan struct {
	noStart bool          // the start never returns
	startIn time.Duration // how long it takes
	answers []reply
}

// reply is one turn's answer, after a wait; an empty raw never answers.
type reply struct {
	// beats are reported before anything else, each after its wait.
	beats []beat
	after time.Duration
	raw   string
	err   error // the turn fails with it, after the wait
}

// beat is one report that the process is alive.
type beat struct{ wait, extra time.Duration }

// every returns n beats, gap apart.
func every(gap time.Duration, n int) []beat {
	return slices.Repeat([]beat{{wait: gap}}, n)
}

// yes answers the envelope's last message with "Yes.".
const yes = "yes"

var msgID = regexp.MustCompile(`<msg id="(m\d+)"`)

// stall starts sessions that follow their plans, in order.
type stall struct {
	plans    []plan
	sessions []*stalled
}

type stalled struct {
	answers []reply
	closed  bool
}

func (s *stall) start(ctx context.Context, _, _ string) (front.Session, error) {
	p := s.plans[len(s.sessions)]
	ss := &stalled{answers: p.answers}
	s.sessions = append(s.sessions, ss)
	if p.noStart {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	select {
	case <-time.After(p.startIn):
		return ss, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (s *stalled) Turn(ctx context.Context, text string) (front.Answer, error) {
	var r reply
	if len(s.answers) > 0 {
		r, s.answers = s.answers[0], s.answers[1:]
	}
	for _, b := range r.beats {
		select {
		case <-time.After(b.wait):
			front.Alive(ctx, b.extra)
		case <-ctx.Done():
			return front.Answer{}, ctx.Err()
		}
	}
	if r.raw == "" && r.err == nil {
		<-ctx.Done()
		return front.Answer{}, ctx.Err()
	}
	select {
	case <-time.After(r.after):
		if r.raw == yes {
			ids := msgID.FindAllStringSubmatch(text, -1)
			r.raw = `<reply to="web_chat" re="` + ids[len(ids)-1][1] + `">Yes.</reply>`
		}
		return front.Answer{Raw: r.raw}, r.err
	case <-ctx.Done():
		return front.Answer{}, ctx.Err()
	}
}

func (s *stalled) Close() error {
	s.closed = true
	return nil
}

// advisor is Config.Advise in a test; nil for none.
type advisor = func(context.Context, string, string) (string, float64, error)

func stallFront(t *testing.T, s *stall) *front.Front {
	t.Helper()
	return advisedFront(t, s, nil)
}

func advisedFront(t *testing.T, s *stall, advise advisor) *front.Front {
	t.Helper()
	f, _ := advisedFrontMem(t, s, advise)
	return f
}

// advisedFrontMem is advisedFront, also returning the items it emits.
func advisedFrontMem(t *testing.T, s *stall, advise advisor) (*front.Front, *trace.Mem) {
	t.Helper()
	d := setup.Default()
	d.Operators = []persona.Operator{{ID: "me", Name: "Sam Rivera", CallAs: "Sam"}}
	c, p, o, err := d.For("me")
	if err != nil {
		t.Fatal(err)
	}
	mem := &trace.Mem{}
	f, err := front.New(front.Config{Catalog: c, Persona: p, Operator: o, Start: s.start, Sink: mem, Advise: advise})
	if err != nil {
		t.Fatal(err)
	}
	return f, mem
}

// cutLine is what a message gets when its turn was cut.
const cutLine = "I didn't do that: Claude didn't answer in time. Please ask me again in a few minutes."

func texts(out front.Output) []string {
	var s []string
	for _, d := range out.Deliveries {
		s = append(s, d.Text)
	}
	return s
}

// TestHungSession: a model process that never answers is ended, the
// operator hears of it, and the next turn has a new one.
func TestHungSession(t *testing.T) {
	t.Parallel()
	hung := plan{}
	ok := func(raw string) plan { return plan{answers: []reply{{raw: raw}}} }
	const answer = `<reply to="telegram_chat" re="m1">Here.</reply>`
	for _, tc := range []struct {
		name  string
		in    front.Input
		plans []plan
		want  []string
		fails bool
	}{
		{"chat", front.Input{Msgs: []front.Msg{msg("a", "telegram_chat", "hi")}}, []plan{hung, hung}, []string{cutLine}, true},
		{"call", front.Input{Msgs: []front.Msg{msg("a", "telegram_call", "hi")}}, []plan{hung, hung}, []string{cutLine}, true},
		{"note", front.Input{Notes: []front.Note{{ID: "n", Kind: front.NoteTell, Text: "The table is booked."}}}, []plan{hung, hung}, []string{"The table is booked."}, true},
		{"call note", front.Input{Notes: []front.Note{{ID: "n", Kind: front.NoteCall, Text: "The oven is on."}}}, []plan{hung, hung}, []string{"The oven is on."}, true},
		{"fresh session answers", front.Input{Msgs: []front.Msg{msg("a", "telegram_chat", "hi")}}, []plan{hung, ok(answer)}, []string{"Here."}, false},
		{"start", front.Input{Msgs: []front.Msg{msg("a", "telegram_chat", "hi")}}, []plan{{noStart: true}}, []string{cutLine}, true},
		{"fresh session does not start", front.Input{Msgs: []front.Msg{msg("a", "telegram_chat", "hi")}}, []plan{hung, {noStart: true}}, []string{cutLine}, true},
		// What the first answer got right is kept.
		{"format retry", front.Input{Msgs: []front.Msg{msg("a", "telegram_chat", "hi"), msg("b", "telegram_chat", "ok?")}},
			[]plan{{answers: []reply{{raw: answer}}}}, []string{"Here.", cutLine}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				answers := plan{answers: []reply{{raw: yes}}}
				s := &stall{plans: append(slices.Clone(tc.plans), answers)}
				f := stallFront(t, s)
				began := time.Now()
				out, err := f.Handle(t.Context(), tc.in)
				if (err != nil) != tc.fails || !slices.Equal(texts(out), tc.want) {
					t.Fatalf("deliveries %q, err %v; want %q", texts(out), err, tc.want)
				}
				if took := time.Since(began); took > 10*time.Minute {
					t.Errorf("took %s", took)
				}
				hungSessions := s.sessions
				if !tc.fails {
					hungSessions = s.sessions[:1] // the fresh one stays
				}
				for i, ss := range hungSessions {
					if !ss.closed && !tc.plans[i].noStart {
						t.Errorf("session %d is still running", i)
					}
				}
				if !tc.fails {
					return
				}
				// The next message is answered, by a new session.
				s.plans = append(s.plans[:len(s.sessions)], answers)
				out, err = f.Handle(t.Context(), front.Input{Msgs: []front.Msg{msg("z", "web_chat", "still there?")}})
				if err != nil || !slices.Equal(texts(out), []string{"Yes."}) {
					t.Errorf("next turn: %q, %v", texts(out), err)
				}
			})
		})
	}
}

// TestSilenceLimit: a process that says nothing for 90 s is cut; one that
// goes on reporting, such as retries or a long answer as it streams, is not,
// up to the limit of the whole turn, and of the message for both tries.
func TestSilenceLimit(t *testing.T) {
	t.Parallel()
	const s = time.Second
	for _, tc := range []struct {
		name  string
		reply reply
		cut   time.Duration // of each of the two tries; 0: not cut
	}{
		{"silent", reply{}, 90 * s},
		{"silent after a while", reply{beats: every(30*s, 2)}, 150 * s},
		{"silent after an announced wait", reply{beats: []beat{{extra: 60 * s}}}, 150 * s},
		{"answers after 89 s", reply{after: 89 * s, raw: yes}, 0},
		// 328 s is the slowest report of a failing service measured, 48 s the
		// longest gap before one.
		{"slow retries", reply{beats: every(48*s, 6), after: 40 * s, raw: yes}, 0},
		{"long answer that streams", reply{beats: every(5*s, 70), raw: yes}, 0},
		{"announced wait", reply{beats: []beat{{extra: 2 * time.Minute}}, after: 3 * time.Minute, raw: yes}, 0},
		{"announced wait past the turn's limit", reply{beats: []beat{{extra: time.Hour}}}, 6 * time.Minute},
		{"reporting for ever", reply{beats: every(30*s, 100)}, 6 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				p := plan{answers: []reply{tc.reply}}
				st := &stall{plans: []plan{p, p}}
				began := time.Now()
				out, err := stallFront(t, st).Handle(t.Context(), front.Input{Msgs: []front.Msg{msg("a", "web_chat", "hi")}})
				took := time.Since(began)
				if tc.cut == 0 {
					if err != nil || !slices.Equal(texts(out), []string{"Yes."}) || len(st.sessions) != 1 {
						t.Errorf("%q, %v, %d sessions after %s", texts(out), err, len(st.sessions), took)
					}
					return
				}
				if err == nil || !slices.Equal(texts(out), []string{cutLine}) {
					t.Errorf("%q, %v", texts(out), err)
				}
				if want := min(2*tc.cut, 10*time.Minute); took != want {
					t.Errorf("took %s, want %s", took, want)
				}
			})
		})
	}
}

// TestMessageLimit: all the tries of one message share 10 minutes, though
// each is within its own limit, and the first try has all of its own.
func TestMessageLimit(t *testing.T) {
	t.Parallel()
	const s, m = time.Second, time.Minute
	// after returns a reply that comes d later, from a process that reports.
	after := func(d time.Duration, r reply) reply {
		r.beats = every(30*s, int(d/(30*s)))
		r.after = d % (30 * s)
		return r
	}
	hung := after(time.Hour, reply{})
	answer := reply{raw: yes}
	refused := reply{raw: "no blocks"}
	broken := reply{err: errors.New("broken")}
	slowStart := 119 * s
	advises := func(d time.Duration) advisor {
		return func(ctx context.Context, _, _ string) (string, float64, error) {
			select {
			case <-time.After(d):
				return "Reply yes.", 0, nil
			case <-ctx.Done():
				return "", 0, ctx.Err()
			}
		}
	}
	for _, tc := range []struct {
		name   string
		plans  []plan
		advise advisor
		want   string
		took   time.Duration
	}{
		{"a healthy long first answer", []plan{{startIn: slowStart, answers: []reply{after(359*s, answer)}}}, nil, "Yes.", slowStart + 359*s},
		// A service that is slow to fail: claude's retries, on both tries.
		{"two slow failures", []plan{{answers: []reply{after(328*s, broken)}}, {answers: []reply{after(328*s, broken)}}}, nil, cutLine, 10 * m},
		{"a second try after a turn cut at its limit", []plan{{answers: []reply{hung}}, {answers: []reply{after(239*s, answer)}}}, nil, "Yes.", 6*m + 239*s},
		{"two slow starts", []plan{{startIn: slowStart, answers: []reply{hung}}, {startIn: slowStart, answers: []reply{answer}}}, nil, "Yes.", 2*slowStart + 6*m},
		{"no time for the second turn", []plan{{startIn: slowStart, answers: []reply{hung}}, {startIn: slowStart, answers: []reply{after(5*s, answer)}}}, nil, cutLine, 10 * m},
		{"a slow second start", []plan{{answers: []reply{after(359*s, broken)}}, {startIn: slowStart, answers: []reply{after(3*m, answer)}}}, nil, cutLine, 10 * m},
		{"format retry", []plan{{answers: []reply{after(5*m, refused), hung}}}, nil, cutLine, 10 * m},
		// The answers were refused and the advisor is out of time: the
		// fallback for that, not for a session that failed.
		{"advice", []plan{{answers: []reply{after(4*m, refused), after(4*m, refused)}}}, advises(239 * s), front.FallbackReply, 10 * m},
		{"advised retry", []plan{{answers: []reply{after(4*m, refused), after(4*m, refused), hung}}}, advises(m), cutLine, 10 * m},
		// Two starts, two turns, a format retry, advice and an advised retry.
		{"the whole chain", []plan{
			{startIn: slowStart, answers: []reply{after(3*m, broken)}},
			{startIn: 30 * s, answers: []reply{after(m, refused), after(m, refused), hung}},
		}, advises(m), cutLine, 10 * m},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				st := &stall{plans: tc.plans}
				f := advisedFront(t, st, tc.advise)
				began := time.Now()
				out, _ := f.Handle(t.Context(), front.Input{Msgs: []front.Msg{msg("a", "web_chat", "hi")}})
				if took := time.Since(began); !slices.Equal(texts(out), []string{tc.want}) || took != tc.took {
					t.Errorf("%q after %s, want %q after %s", texts(out), took, tc.want, tc.took)
				}
				// The next message has its own time.
				st.plans = append(st.plans[:len(st.sessions)], plan{answers: []reply{after(5*m, answer)}})
				if len(st.sessions) > 0 && !st.sessions[len(st.sessions)-1].closed {
					st.sessions[len(st.sessions)-1].answers = []reply{after(5*m, answer)}
				}
				out, err := f.Handle(t.Context(), front.Input{Msgs: []front.Msg{msg("z", "web_chat", "again")}})
				if err != nil || !slices.Equal(texts(out), []string{"Yes."}) {
					t.Errorf("next message: %q, %v", texts(out), err)
				}
			})
		})
	}
	// The line of a cut by the shared limit names it, once for the message.
	t.Run("format retry says the shared limit ran out", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			st := &stall{plans: []plan{{answers: []reply{after(5*m, refused), hung}}}}
			f, mem := advisedFrontMem(t, st, nil)
			out, _ := f.Handle(t.Context(), front.Input{Msgs: []front.Msg{msg("a", "web_chat", "hi")}})
			if !slices.Equal(texts(out), []string{cutLine}) {
				t.Errorf("%q, want %q", texts(out), cutLine)
			}
			const ran = "the 10m0s for the message ran out"
			var problems []string
			for _, it := range mem.Items() {
				if it.Type == "front.problem" {
					data, _ := it.Data.(map[string]any)
					p, _ := data["problem"].(string)
					problems = append(problems, p)
				}
			}
			if !slices.ContainsFunc(problems, func(p string) bool { return strings.Contains(p, ran) }) {
				t.Errorf("problems %q, want one saying %q", problems, ran)
			}
		})
	})
	// The first message is answered with a task; the shared limit cuts the
	// format retry for the second. The first keeps its task, the second
	// gets its line once.
	t.Run("a task kept when the shared limit cuts the next", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			taskAnswer := reply{raw: `<reply to="web_chat" re="m1">Sure.</reply><task re="m1">water the plants</task>`}
			st := &stall{plans: []plan{{answers: []reply{after(5*m, taskAnswer), hung}}}}
			f := advisedFront(t, st, nil)
			began := time.Now()
			out, _ := f.Handle(t.Context(), front.Input{Msgs: []front.Msg{msg("a", "web_chat", "water them"), msg("b", "web_chat", "and the cat")}})
			if took := time.Since(began); !slices.Equal(texts(out), []string{"Sure.", cutLine}) || len(out.Tasks) != 1 || took != 10*m {
				t.Errorf("%q with %d tasks after %s, want %q with 1 task after %s", texts(out), len(out.Tasks), took, []string{"Sure.", cutLine}, 10*m)
			}
		})
	})
}

// TestWarmHangs: a warm-up that never returns is given up, so it doesn't keep
// the first message waiting for ever.
func TestWarmHangs(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := &stall{plans: []plan{{noStart: true}, {answers: []reply{{raw: yes}}}}}
		f := stallFront(t, s)
		if err := f.Warm(t.Context()); err == nil {
			t.Fatal("warm-up: want an error")
		}
		out, err := f.Handle(t.Context(), front.Input{Msgs: []front.Msg{msg("a", "web_chat", "hi")}})
		if err != nil || !slices.Equal(texts(out), []string{"Yes."}) {
			t.Errorf("%q, %v", texts(out), err)
		}
	})
}
