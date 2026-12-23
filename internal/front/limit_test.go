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
	after time.Duration
	raw   string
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
const cutLine = "I didn't do that: Claude's service is overloaded or can't be reached. Please ask me again in a few minutes."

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

// TestSlowTurn: an honest slow turn, such as one during which claude retries
// an overloaded service, is not cut.
func TestSlowTurn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := &stall{plans: []plan{{answers: []reply{{after: 3*time.Minute + 30*time.Second, raw: yes}}}}}
		out, err := stallFront(t, s).Handle(t.Context(), front.Input{Msgs: []front.Msg{msg("a", "web_chat", "hi")}})
		if err != nil || !slices.Equal(texts(out), []string{"Yes."}) || len(s.sessions) != 1 {
			t.Errorf("%q, %v, %d sessions", texts(out), err, len(s.sessions))
		}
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
