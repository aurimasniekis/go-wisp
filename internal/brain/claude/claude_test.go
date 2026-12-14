package claude_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/claude/headless"
	"github.com/aurimasniekis/go-x/claude/headless/headlesstest"

	"github.com/aurimasniekis/go-wisp/internal/brain"
	"github.com/aurimasniekis/go-wisp/internal/brain/claude"
)

func TestMain(m *testing.M) {
	headlesstest.Main()
	os.Exit(m.Run())
}

const sid = "11111111-1111-4111-8111-111111111111"

const toolUse = `{"type":"assistant","parent_tool_use_id":null,"session_id":"` + sid + `","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-test",` +
	`"content":[{"type":"thinking","thinking":"two Toms: ask","signature":"x"},{"type":"tool_use","id":"tu1","name":"mcp__brain__ask","input":{"question":"Which Tom?"}}],` +
	`"stop_reason":"tool_use","usage":{"input_tokens":10,"output_tokens":5}}}`

const toolResult = `{"type":"user","parent_tool_use_id":null,"session_id":"` + sid + `","message":{"role":"user",` +
	`"content":[{"type":"tool_result","tool_use_id":"tu1","content":[{"type":"text","text":"Asked."}]}]}}`

const subagent = `{"type":"assistant","parent_tool_use_id":"tu0","session_id":"` + sid + `","message":{"id":"msg_s","type":"message","role":"assistant","model":"claude-test",` +
	`"content":[{"type":"tool_use","id":"tu9","name":"Read","input":{}}],"stop_reason":"tool_use","usage":{"input_tokens":1,"output_tokens":1}}}`

func result(cost string) string {
	return `{"type":"result","subtype":"success","is_error":false,"result":"","duration_ms":90,"duration_api_ms":80,"num_turns":2,"total_cost_usd":` + cost +
		`,"usage":{"input_tokens":12,"output_tokens":7,"cache_read_input_tokens":3000,"cache_creation_input_tokens":40},"session_id":"` + sid + `"}`
}

func TestTurns(t *testing.T) {
	t.Parallel()
	fake, err := headlesstest.New(headlesstest.Script{
		headlesstest.Handshake(),
		headlesstest.Expect("user"),
		headlesstest.Emit(headlesstest.Init(sid), toolUse, subagent, toolResult, headlesstest.Assistant("waiting"), result("0.02")),
		headlesstest.Expect("user"),
		headlesstest.Emit(headlesstest.Init(sid), headlesstest.Assistant("done"), result("0.05")),
		headlesstest.WaitEOF(),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer fake.Close()
	root := t.TempDir()
	eng := claude.New(claude.Config{WorkRoot: root, Env: map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": "secret"},
		Options: []headless.Option{headless.WithBinary(fake.Path())}})
	conv, err := eng.Start(t.Context(), brain.StartSpec{Thread: "01J/x", Model: "sonnet", Prompt: "be a brain session", Resume: "prev-session",
		Skills: map[string]string{"groceries": "---\nname: groceries\n---\nOne reminder per item."}})
	if err != nil {
		t.Fatal(err)
	}
	defer conv.Close()

	res, err := conv.Turn(t.Context(), "<turn/>")
	if err != nil {
		t.Fatal(err)
	}
	if res.SessionID != sid || res.Model != "claude-test" || res.Steps != 2 || res.CacheRead != 3000 || res.CostUSD != 0.02 {
		t.Errorf("turn 1 = %+v", res)
	}
	if len(res.Tools) != 1 || res.Tools[0].Name != "mcp__brain__ask" || res.Tools[0].Output != "Asked." {
		t.Errorf("tools = %+v", res.Tools)
	}
	if len(res.Thinking) != 1 || res.Thinking[0] != "two Toms: ask" || res.Text != "waiting" {
		t.Errorf("thinking %q text %q", res.Thinking, res.Text)
	}
	res, err = conv.Turn(t.Context(), "<turn/>")
	if err != nil {
		t.Fatal(err)
	}
	if d := res.CostUSD - 0.03; d > 1e-9 || d < -1e-9 {
		t.Errorf("turn 2 cost = %v, want 0.03", res.CostUSD)
	}
	if err := conv.Close(); err != nil {
		t.Fatal(err)
	}

	skill, err := os.ReadFile(filepath.Join(root, "01J_x", ".claude", "skills", "groceries", "SKILL.md"))
	if err != nil || !strings.Contains(string(skill), "One reminder per item.") {
		t.Fatalf("skill: %q %v", skill, err)
	}
	calls, err := fake.Calls()
	if err != nil || len(calls) != 1 {
		t.Fatalf("calls = %d %v", len(calls), err)
	}
	args := calls[0].Args
	for _, want := range []string{"--permission-mode=bypassPermissions", "--append-system-prompt=be a brain session",
		"--resume=prev-session", "--model=sonnet", "--setting-sources=project", "--max-turns=40"} {
		if !slices.Contains(args, want) {
			t.Errorf("args miss %s: %q", want, args)
		}
	}
	if v, ok := calls[0].Getenv("CLAUDE_CODE_OAUTH_TOKEN"); !ok || v != "secret" {
		t.Error("credential not passed")
	}
	want, _ := filepath.EvalSymlinks(filepath.Join(root, "01J_x"))
	if got, _ := filepath.EvalSymlinks(calls[0].Dir); got != want {
		t.Errorf("dir = %q, want %q", got, want)
	}
}
