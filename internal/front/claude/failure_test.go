package claude_test

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/claude/headless"
	"github.com/aurimasniekis/go-x/claude/headless/headlesstest"
	"github.com/aurimasniekis/go-x/claude/settings"

	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/front/claude"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

// failNow is the clock of the failure tests, 11:30 in the operator's zone.
var failNow = time.Date(2026, 12, 14, 9, 30, 0, 0, time.UTC)

// The lines below have the shape of what claude 2.1.317 writes for each
// failure.
func apiError(kind, text string, status int) []string {
	code := ""
	if status != 0 {
		code = `,"api_error_status":` + strconv.Itoa(status)
	}
	return []string{
		`{"type":"assistant","parent_tool_use_id":null,"error":"` + kind + `","session_id":"` + sid + `","message":{"id":"msg_e","type":"message","role":"assistant","model":"<synthetic>","content":[{"type":"text","text":"` + text + `"}]}}`,
		`{"type":"result","subtype":"success","is_error":true,"result":"` + text + `"` + code + `,"duration_ms":9,"num_turns":1,"total_cost_usd":0,"usage":{},"session_id":"` + sid + `"}`,
	}
}

func limitEvent(info string) string {
	return `{"type":"rate_limit_event","rate_limit_info":{` + info + `},"session_id":"` + sid + `"}`
}

func usageLimit(resets time.Time) []string {
	info := `"status":"rejected","rateLimitType":"five_hour"`
	if !resets.IsZero() {
		info += `,"resetsAt":` + strconv.FormatInt(resets.Unix(), 10)
	}
	return append([]string{limitEvent(info)}, apiError("rate_limit", "raw: limit reached", 429)...)
}

func failingFront(t *testing.T, cfg claude.Config, lines []string) (*front.Front, *headlesstest.Fake, *trace.Mem) {
	t.Helper()
	script := headlesstest.Script{headlesstest.Handshake(), headlesstest.Expect("user"),
		headlesstest.Emit(append([]string{headlesstest.Init(sid)}, lines...)...), headlesstest.WaitEOF()}
	fake, err := headlesstest.New(script)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fake.Close() })
	cfg.Options = append([]headless.Option{headless.WithBinary(fake.Path())}, cfg.Options...)
	d := setup.Default()
	d.Operators = []persona.Operator{{ID: "me", Name: "Sam Rivera", CallAs: "Sam", Zone: "Europe/Vilnius"}}
	c, p, o, err := d.For("me")
	if err != nil {
		t.Fatal(err)
	}
	mem := &trace.Mem{}
	f, err := front.New(front.Config{Catalog: c, Persona: p, Operator: o, Start: claude.Starter(cfg), Sink: mem,
		Now: func() time.Time { return failNow }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f, fake, mem
}

func starts(t *testing.T, fake *headlesstest.Fake) int {
	t.Helper()
	calls, err := fake.Calls()
	if err != nil {
		t.Fatal(err)
	}
	return len(calls)
}

// answeredWith asks on source and checks the one line that comes back, and
// that it counts as the message's answer.
func answeredWith(t *testing.T, f *front.Front, mem *trace.Mem, source, want string) {
	t.Helper()
	in := front.Input{Msgs: []front.Msg{{ID: "c1", Source: source, Text: "book a table", At: failNow}}}
	out, err := f.Handle(t.Context(), in)
	if err == nil {
		t.Fatal("want the session's error")
	}
	if len(out.Deliveries) != 1 || out.Deliveries[0].Text != want || out.Deliveries[0].Target != source || out.Deliveries[0].Re != "c1" {
		t.Fatalf("deliveries %+v, want %q", out.Deliveries, want)
	}
	if !slices.ContainsFunc(mem.Items(), func(it trace.Item) bool {
		d, _ := it.Data.(map[string]any)
		return it.Type == "front.block" && d["re"] == "c1"
	}) {
		t.Error("no front.block: the message would be given again")
	}
}

func causeOf(mem *trace.Mem, typ string) (cause, resets any) {
	for _, it := range mem.Items() {
		if d, ok := it.Data.(map[string]any); ok && it.Type == typ && d["cause"] != nil {
			return d["cause"], d["resets_at"]
		}
	}
	return nil, nil
}

// TestFailedTurnSaysWhy: a turn whose session fails tells the operator why,
// in plain words, on text and on a call.
func TestFailedTurnSaysWhy(t *testing.T) {
	t.Parallel()
	const (
		limit    = "I didn't do that: Claude's usage limit is reached"
		signIn   = "I didn't do that: the Claude sign-in is missing or has expired. It has to be set up again before I can help."
		service  = "I didn't do that: Claude's service is overloaded or can't be reached. Please ask me again in a few minutes."
		noCredit = "I didn't do that: the Claude account has no credit left. It has to be topped up before I can help."
		other    = "I didn't do that: something went wrong. Please ask me again."
	)
	later := func(d time.Duration) []string { return usageLimit(failNow.Add(d)) }
	for _, tc := range []struct {
		name, cause, want string
		lines             []string
		starts            int // no second session where it can only fail again
	}{
		{"limit today", "usage_limit", limit + " and resets at 14:30. Please ask me again after that.", later(3 * time.Hour), 1},
		{"limit tomorrow", "usage_limit", limit + " and resets tomorrow at 09:00. Please ask me again after that.", later(21*time.Hour + 30*time.Minute), 1},
		{"limit this week", "usage_limit", limit + " and resets on Thursday at 11:30. Please ask me again after that.", later(72 * time.Hour), 1},
		{"limit later", "usage_limit", limit + " and resets on 4 January at 11:30. Please ask me again after that.", later(21 * 24 * time.Hour), 1},
		{"limit without a time", "usage_limit", limit + ". Please ask me again later.", usageLimit(time.Time{}), 1},
		{"not logged in", "sign_in", signIn, apiError("authentication_failed", "raw: not logged in", 0), 2},
		{"expired", "sign_in", signIn, apiError("authentication_failed", "raw: token expired", 401), 2},
		{"organisation", "sign_in", signIn, apiError("oauth_org_not_allowed", "raw: org", 403), 2},
		{"overloaded", "service", service, apiError("server_error", "raw: overloaded", 529), 1},
		{"unreachable", "service", service, apiError("server_error", "raw: ECONNREFUSED", 0), 1},
		// A passing 429 rejects too, but names no limit and no reset time.
		{"busy", "service", service, append([]string{limitEvent(`"status":"rejected"`)}, apiError("rate_limit", "raw: slow down", 429)...), 1},
		{"no credit", "no_credit", noCredit, apiError("billing_error", "raw: balance too low", 400), 1},
		{"anything else", "other", other, apiError("invalid_request", "raw: bad", 400), 2},
	} {
		for _, source := range []string{"telegram_chat", "telegram_call"} {
			t.Run(tc.name+" on "+source, func(t *testing.T) {
				t.Parallel()
				f, fake, mem := failingFront(t, claude.Config{}, tc.lines)
				answeredWith(t, f, mem, source, tc.want)
				if n := starts(t, fake); n != tc.starts {
					t.Errorf("%d sessions, want %d", n, tc.starts)
				}
				if calls, err := fake.Calls(); err != nil {
					t.Error(err)
				} else if n, _ := calls[0].Getenv("CLAUDE_CODE_MAX_RETRIES"); n != "5" {
					t.Errorf("claude retries %q times", n)
				}
				if strings.Contains(tc.want, "raw:") {
					t.Error("raw error text in the line")
				}
				for _, typ := range []string{"front.problem", "front.fallback"} {
					if cause, resets := causeOf(mem, typ); cause != tc.cause || (resets != nil) != strings.Contains(tc.want, "resets ") {
						t.Errorf("%s: cause %v, resets_at %v", typ, cause, resets)
					}
				}
			})
		}
	}
}

// TestSessionThatDoesNotStart: the operator hears that too.
func TestSessionThatDoesNotStart(t *testing.T) {
	t.Parallel()
	t.Run("credential", func(t *testing.T) {
		t.Parallel()
		f, _, mem := failingFront(t, claude.Config{Auth: func() (settings.Auth, error) { return settings.Auth{}, errors.New("raw: no such secret") }}, nil)
		answeredWith(t, f, mem, "telegram_chat", "I didn't do that: the Claude sign-in is missing or has expired. It has to be set up again before I can help.")
	})
	// A note is passed on as it is, with no thread ids to give it yet.
	t.Run("note", func(t *testing.T) {
		t.Parallel()
		f, _, _ := failingFront(t, claude.Config{Options: []headless.Option{headless.WithBinary("/nonexistent/claude")}}, nil)
		out, err := f.Handle(t.Context(), front.Input{Notes: []front.Note{{ID: "n-1", Thread: "J1", Kind: front.NoteTell, Text: "The table is booked.", At: failNow}}})
		if err == nil || len(out.Deliveries) != 1 || out.Deliveries[0].Text != "The table is booked." {
			t.Fatalf("output %+v, err %v", out, err)
		}
	})
	t.Run("no claude", func(t *testing.T) {
		t.Parallel()
		f, _, mem := failingFront(t, claude.Config{Options: []headless.Option{headless.WithBinary("/nonexistent/claude")}}, nil)
		answeredWith(t, f, mem, "telegram_call",
			"I didn't do that: Claude Code is not installed or can't run on the server. It has to be set up before I can help.")
		for _, typ := range []string{"front.problem", "front.fallback"} {
			if cause, _ := causeOf(mem, typ); cause != "not_installed" {
				t.Errorf("%s: cause %v", typ, cause)
			}
		}
	})
}
