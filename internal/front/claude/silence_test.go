package claude_test

import (
	"context"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aurimasniekis/go-x/claude/headless"

	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/front/claude"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

// written is one of claude's lines, a wait after the one before it.
type written struct {
	wait time.Duration
	line string
}

// timed is a session that writes its lines on the test's clock and then,
// when quiet, nothing more.
type timed struct {
	lines []written
	quiet bool
	turns *int
}

func (s timed) Turn(ctx context.Context, _ string) (front.Answer, error) {
	*s.turns++
	see := claude.Watcher(ctx)
	for _, w := range s.lines {
		select {
		case <-time.After(w.wait):
		case <-ctx.Done():
			return front.Answer{}, ctx.Err()
		}
		m, err := headless.Decode([]byte(w.line))
		if err != nil {
			return front.Answer{}, err
		}
		see(m)
	}
	if s.quiet {
		<-ctx.Done()
		return front.Answer{}, ctx.Err()
	}
	return front.Answer{Raw: `<none re="m1" why="test"/>`}, nil
}

func (timed) Close() error { return nil }

// TestSilence: how long the Front lets claude say nothing, by what it wrote
// last. A cut turn is sent once more, so a cut one takes twice as long.
func TestSilence(t *testing.T) {
	t.Parallel()
	const (
		s    = time.Second
		ping = `{"type":"stream_event","session_id":"` + sid + `","event":{"type":"ping"}}`
	)
	// pings every 10 s for 5 minutes, as claude writes them while it thinks.
	pinged := append([]written{{0, thinkStart}}, slices.Repeat([]written{{10 * s, ping}}, 30)...)
	for _, tc := range []struct {
		name  string
		lines []written
		quiet bool
		took  time.Duration // of the whole message
	}{
		{"stream dies while thinking", []written{{0, thinkStart}, {s, thinkDelta}}, true, 2 * 181 * s},
		{"stream dies while redacted thinking", []written{{0, redactStart}}, true, 2 * 180 * s},
		{"thinking with pings", append(pinged, written{10 * s, blockStop}), false, 310 * s},
		{"pings stop while thinking", []written{{0, thinkStart}, {100 * s, ping}}, true, 2 * 280 * s},
		{"silent after thinking", []written{{0, thinkStart}, {s, blockStop}}, true, 2 * 91 * s},
		{"freezes while compacting", []written{{0, compacting}}, true, 2 * 90 * s},
		{"compaction that repeats its status", []written{{0, compacting}, {30 * s, compacting}, {30 * s, compacting}, {15 * s, statusNone}, {0, compact}}, false, 75 * s},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				d := setup.Default()
				d.Operators = []persona.Operator{{ID: "me", Name: "Sam Rivera", CallAs: "Sam"}}
				c, p, o, err := d.For("me")
				if err != nil {
					t.Fatal(err)
				}
				turns := 0
				f, err := front.New(front.Config{Catalog: c, Persona: p, Operator: o, Sink: &trace.Mem{},
					Start: func(context.Context, string, string) (front.Session, error) {
						return timed{lines: tc.lines, quiet: tc.quiet, turns: &turns}, nil
					}})
				if err != nil {
					t.Fatal(err)
				}
				began := time.Now()
				_, err = f.Handle(t.Context(), front.Input{Msgs: []front.Msg{{ID: "a", Source: "web_chat", Text: "hi"}}})
				took := time.Since(began)
				wantTurns := 1
				if tc.quiet {
					wantTurns = 2
				}
				if (err != nil) != tc.quiet || turns != wantTurns || took != tc.took {
					t.Errorf("%d turns in %s, %v; want %d in %s", turns, took, err, wantTurns, tc.took)
				}
			})
		})
	}
}
