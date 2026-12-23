package claude_test

import (
	"strconv"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/claude/headless/headlesstest"

	"github.com/aurimasniekis/go-wisp/internal/brain"
	"github.com/aurimasniekis/go-wisp/internal/claudefail"
)

// TestTurnSaysWhyItFailed: a turn's error carries its cause.
func TestTurnSaysWhyItFailed(t *testing.T) {
	t.Parallel()
	resets := time.Date(2027, 1, 4, 9, 30, 0, 0, time.UTC)
	failed := func(kind string, status int) []string {
		return []string{
			`{"type":"assistant","parent_tool_use_id":null,"error":"` + kind + `","session_id":"` + sid + `","message":{"id":"msg_e","type":"message","role":"assistant","content":[{"type":"text","text":"no"}]}}`,
			`{"type":"result","subtype":"success","is_error":true,"result":"no","api_error_status":` + strconv.Itoa(status) + `,"total_cost_usd":0,"usage":{},"session_id":"` + sid + `"}`,
		}
	}
	limit := `{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","rateLimitType":"seven_day","resetsAt":` +
		strconv.FormatInt(resets.Unix(), 10) + `},"session_id":"` + sid + `"}`
	for name, tc := range map[string]struct {
		lines  []string
		cause  claudefail.Cause
		resets time.Time
	}{
		"usage limit": {append([]string{limit}, failed("rate_limit", 429)...), claudefail.UsageLimit, resets},
		"sign-in":     {failed("authentication_failed", 401), claudefail.SignIn, time.Time{}},
		"overloaded":  {failed("server_error", 529), claudefail.Service, time.Time{}},
		"no credit":   {failed("billing_error", 400), claudefail.NoCredit, time.Time{}},
		"other":       {failed("invalid_request", 400), claudefail.Other, time.Time{}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			eng, _ := engineWith(t, headlesstest.Script{headlesstest.Handshake(), headlesstest.Expect("user"),
				headlesstest.Emit(append([]string{headlesstest.Init(sid)}, tc.lines...)...), headlesstest.WaitEOF()})
			conv, err := eng.Start(t.Context(), brain.StartSpec{Thread: "J1"})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = conv.Close() }()
			_, err = conv.Turn(t.Context(), "go", nil)
			if err == nil {
				t.Fatal("no error")
			}
			if cause, at := claudefail.Of(err); cause != tc.cause || !at.Equal(tc.resets) {
				t.Errorf("cause %q, resets %v", cause, at)
			}
		})
	}
}
