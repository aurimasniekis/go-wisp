package claude_test

import (
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/claude/headless"
	"github.com/aurimasniekis/go-x/claude/headless/headlesstest"

	"github.com/aurimasniekis/go-wisp/internal/front/claude"
)

func TestMain(m *testing.M) {
	headlesstest.Main()
	os.Exit(m.Run())
}

const sid = "11111111-1111-4111-8111-111111111111"

func delta(text string) string {
	return `{"type":"stream_event","session_id":"` + sid + `","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"` +
		strings.ReplaceAll(text, `"`, `\"`) + `"}}}`
}

func result(text string, cost float64, cacheRead int) string {
	return `{"type":"result","subtype":"success","is_error":false,"result":"` + strings.ReplaceAll(text, `"`, `\"`) +
		`","duration_ms":90,"duration_api_ms":80,"num_turns":1,"total_cost_usd":` + strconv.FormatFloat(cost, 'f', -1, 64) +
		`,"usage":{"input_tokens":12,"output_tokens":7,"cache_read_input_tokens":` + strconv.Itoa(cacheRead) + `},"session_id":"` + sid + `"}`
}

const thinking = `{"type":"assistant","parent_tool_use_id":null,"session_id":"` + sid + `","message":{"id":"msg_t","type":"message","role":"assistant","model":"claude-test",` +
	`"content":[{"type":"thinking","thinking":"they want a short answer","signature":"x"},{"type":"text","text":"<reply to=\"web_chat\" re=\"m1\">Hi.</reply>"}],` +
	`"stop_reason":"end_turn","usage":{"input_tokens":10,"output_tokens":5}}}`

const compact = `{"type":"system","subtype":"compact_boundary","session_id":"` + sid + `","compact_metadata":{"trigger":"auto","pre_tokens":150000}}`

// clock advances 100ms on every read.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(100 * time.Millisecond)
	return c.t
}

func TestSessionTurns(t *testing.T) {
	t.Parallel()
	reply := `<reply to="web_chat" re="m1">Hi.</reply>`
	fake, err := headlesstest.New(headlesstest.Script{
		headlesstest.Handshake(),
		headlesstest.Expect("user"),
		headlesstest.Emit(headlesstest.Init(sid), delta("<reply"), delta(` to="web_chat" re="m1">Hi.</reply>`), thinking, result(reply, 0.002, 3000)),
		headlesstest.Expect("user"),
		headlesstest.Emit(headlesstest.Init(sid), compact, headlesstest.Assistant(`<none re="m2"/>`), result(`<none re="m2"/>`, 0.005, 0)),
		headlesstest.Expect("user"),
		headlesstest.Emit(headlesstest.Init("22222222-2222-4222-8222-222222222222"), headlesstest.Assistant("x"), headlesstest.Result("x")),
		headlesstest.WaitEOF(),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer fake.Close()
	clk := &clock{}
	s, err := claude.Start(t.Context(), claude.Config{Now: clk.now, Options: []headless.Option{headless.WithBinary(fake.Path())}}, "haiku", "be the assistant")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	a, err := s.Turn(t.Context(), `<msg id="m1" source="web_chat">hi</msg>`)
	if err != nil {
		t.Fatal(err)
	}
	if a.Raw != reply || a.SessionID != sid || a.Model != "claude-test" {
		t.Errorf("turn 1: raw=%q sid=%q model=%q", a.Raw, a.SessionID, a.Model)
	}
	if a.TTFT <= 0 || a.FirstWords <= a.TTFT || a.FirstWords >= a.Total {
		t.Errorf("turn 1: ttft=%v first words=%v total=%v", a.TTFT, a.FirstWords, a.Total)
	}
	if a.Usage.CacheRead != 3000 || a.CostUSD != 0.002 {
		t.Errorf("turn 1: usage=%+v cost=%v", a.Usage, a.CostUSD)
	}
	if len(a.Thinking) != 1 || a.Thinking[0] != "they want a short answer" {
		t.Errorf("turn 1: thinking %q", a.Thinking)
	}

	a, err = s.Turn(t.Context(), `<msg id="m2" source="web_chat">thanks</msg>`)
	if err != nil {
		t.Fatal(err)
	}
	if !a.Compacted {
		t.Error("turn 2: compaction not recorded")
	}
	if d := a.CostUSD - 0.003; d > 1e-9 || d < -1e-9 {
		t.Errorf("turn 2: cost = %v, want the difference 0.003", a.CostUSD)
	}

	if _, err = s.Turn(t.Context(), `<msg id="m3" source="web_chat">?</msg>`); err == nil || !strings.Contains(err.Error(), "session id changed") {
		t.Errorf("turn 3: want a session change error, got %v", err)
	}

	calls, err := fake.Calls()
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Join(calls[0].Args, " ")
	for _, want := range []string{"--model=haiku", "--tools=", "--strict-mcp-config", "--setting-sources=", "--disable-slash-commands",
		"--include-partial-messages", "--system-prompt=be the assistant"} {
		if !strings.Contains(args, want) {
			t.Errorf("command line misses %s: %s", want, args)
		}
	}
}
