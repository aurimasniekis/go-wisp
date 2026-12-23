package claude_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/claude/headless"
	"github.com/aurimasniekis/go-x/claude/headless/headlesstest"

	"github.com/aurimasniekis/go-wisp/internal/claudefail"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/front/claude"
)

// The lines below have the shape of what claude 2.1.317 writes.
const (
	apiRetry    = `{"type":"system","subtype":"api_retry","attempt":1,"max_retries":10,"retry_delay_ms":30000,"error_status":529,"error":"overloaded_error","session_id":"` + sid + `"}`
	compacting  = `{"type":"system","subtype":"status","status":"compacting","session_id":"` + sid + `"}`
	statusNone  = `{"type":"system","subtype":"status","status":null,"session_id":"` + sid + `"}`
	thinkStart  = `{"type":"stream_event","session_id":"` + sid + `","event":{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}}`
	redactStart = `{"type":"stream_event","session_id":"` + sid + `","event":{"type":"content_block_start","index":0,"content_block":{"type":"redacted_thinking","data":"x"}}}`
	thinkDelta  = `{"type":"stream_event","session_id":"` + sid + `","event":{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"hm"}}}`
	blockStop   = `{"type":"stream_event","session_id":"` + sid + `","event":{"type":"content_block_stop","index":0}}`
)

func started(t *testing.T, steps ...headlesstest.Step) *claude.Session {
	t.Helper()
	fake, err := headlesstest.New(append(headlesstest.Script{headlesstest.Handshake(), headlesstest.Expect("user")}, steps...))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fake.Close() })
	s, err := claude.Start(t.Context(), claude.Config{Options: []headless.Option{headless.WithBinary(fake.Path())}}, "haiku", "prompt")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// TestAlive: a turn reports each message claude writes, and how much longer
// than usual it may be silent after it.
func TestAlive(t *testing.T) {
	t.Parallel()
	const thinks = 90 * time.Second
	s := started(t, headlesstest.Emit(headlesstest.Init(sid),
		apiRetry,
		compacting, statusNone, compacting, compact,
		thinkStart, thinkDelta, blockStop,
		redactStart, blockStop,
		delta("Hi."), result("Hi.", 0.001, 0)), headlesstest.WaitEOF())
	var got []time.Duration
	ctx := front.WithAlive(t.Context(), func(extra time.Duration) { got = append(got, extra) })
	if _, err := s.Turn(ctx, "hi"); err != nil {
		t.Fatal(err)
	}
	want := []time.Duration{0, // init
		30 * time.Second,
		0, 0, 0, 0,
		thinks, thinks, 0,
		thinks, 0,
		0, 0,
	}
	if !slices.Equal(got, want) {
		t.Errorf("reported %v, want %v", got, want)
	}
}

// TestCutWhileRetrying: a turn cut while claude retries a failing service says
// so; one cut after the retry got an answer under way has no known cause.
func TestCutWhileRetrying(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		lines []string
		want  claudefail.Cause
	}{
		{"silent from the start", []string{headlesstest.Init(sid)}, claudefail.Other},
		{"retrying", []string{headlesstest.Init(sid), apiRetry}, claudefail.Service},
		{"recovered", []string{headlesstest.Init(sid), apiRetry, delta("Hi")}, claudefail.Other},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := started(t, headlesstest.Emit(tc.lines...), headlesstest.Hang())
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			seen := 0
			ctx = front.WithAlive(ctx, func(time.Duration) {
				if seen++; seen == len(tc.lines) {
					cancel()
				}
			})
			_, err := s.Turn(ctx, "hi")
			if cause, _ := claudefail.Of(err); err == nil || cause != tc.want {
				t.Errorf("cause %s, err %v; want %s", cause, err, tc.want)
			}
		})
	}
}
