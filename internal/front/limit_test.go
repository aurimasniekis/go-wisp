package front_test

import (
	"context"
	"regexp"
	"slices"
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
	noStart bool // the start never returns
	answers []reply
}

// reply is one turn's answer, after a wait; an empty raw never answers.
type reply struct {
	// beats are reported before anything else, each after its wait.
	beats []beat
	after time.Duration
	raw   string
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
	return ss, nil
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
	if r.raw == "" {
		<-ctx.Done()
		return front.Answer{}, ctx.Err()
	}
	select {
	case <-time.After(r.after):
		if r.raw == yes {
			ids := msgID.FindAllStringSubmatch(text, -1)
			r.raw = `<reply to="web_chat" re="` + ids[len(ids)-1][1] + `">Yes.</reply>`
		}
		return front.Answer{Raw: r.raw}, nil
	case <-ctx.Done():
		return front.Answer{}, ctx.Err()
	}
}

func (s *stalled) Close() error {
	s.closed = true
	return nil
}

func stallFront(t *testing.T, s *stall) *front.Front {
	t.Helper()
	d := setup.Default()
	d.Operators = []persona.Operator{{ID: "me", Name: "Sam Rivera", CallAs: "Sam"}}
	c, p, o, err := d.For("me")
	if err != nil {
		t.Fatal(err)
	}
	f, err := front.New(front.Config{Catalog: c, Persona: p, Operator: o, Start: s.start, Sink: &trace.Mem{}})
	if err != nil {
		t.Fatal(err)
	}
	return f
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
// up to the limit of the whole turn.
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
		{"busy without saying", reply{beats: []beat{{extra: front.AnyTime}}, after: 5 * time.Minute, raw: yes}, 0},
		{"busy for ever", reply{beats: []beat{{extra: front.AnyTime}}}, 6 * time.Minute},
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
				if took != 2*tc.cut {
					t.Errorf("took %s, want %s", took, 2*tc.cut)
				}
			})
		})
	}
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
