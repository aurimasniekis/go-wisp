package claude_test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/aurimasniekis/go-x/claude/headless"
	"github.com/aurimasniekis/go-x/claude/headless/headlesstest"
	"github.com/aurimasniekis/go-x/claude/settings"
	"gopkg.in/yaml.v3"

	"github.com/aurimasniekis/go-wisp/internal/brain"
	"github.com/aurimasniekis/go-wisp/internal/brain/claude"
	"github.com/aurimasniekis/go-wisp/internal/tools"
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

// initWith is an init message listing MCP servers.
func initWith(servers string) string {
	return strings.Replace(headlesstest.Init(sid), `"mcp_servers":[]`, `"mcp_servers":[`+servers+`]`, 1)
}

func TestTurns(t *testing.T) {
	t.Parallel()
	fake, err := headlesstest.New(headlesstest.Script{
		headlesstest.Handshake(),
		headlesstest.Expect("user"),
		headlesstest.Emit(initWith(`{"name":"brain","status":"connected"},{"name":"orbit","status":"failed"}`), toolUse, subagent, toolResult, headlesstest.Assistant("waiting"), result("0.02")),
		headlesstest.Expect("user"),
		headlesstest.Emit(headlesstest.Init(sid), headlesstest.Assistant("done"), result("0.05")),
		headlesstest.WaitEOF(),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer fake.Close()
	root, err := filepath.EvalSymlinks(t.TempDir()) // a real path, as claude/settings wants
	if err != nil {
		t.Fatal(err)
	}
	var servers tools.Set
	if err := yaml.Unmarshal([]byte(`orbit: {type: http, url: https://orbit.example.com/mcp, headers: {Authorization: "Bearer ${ORBIT_TOKEN}"}, deny: [delete_forever]}`), &servers); err != nil {
		t.Fatal(err)
	}
	profile, err := servers.Profile([]string{"orbit"}, func(string) string { return "orbit-secret" })
	if err != nil {
		t.Fatal(err)
	}
	eng := claude.New(claude.Config{WorkRoot: root, Auth: settings.Auth{OAuthToken: "oauth-secret"}, Profile: profile,
		Options: []headless.Option{headless.WithBinary(fake.Path())}})
	conv, err := eng.Start(t.Context(), brain.StartSpec{Thread: "01J/x", Model: "sonnet", Prompt: "be a brain session", Resume: "prev-session",
		Skills: map[string]string{"groceries": "---\nname: groceries\n---\nOne reminder per item."}, Deny: []string{"mcp__pulse"}})
	if err != nil {
		t.Fatal(err)
	}
	defer conv.Close()

	var ended []brain.ToolCall
	res, err := conv.Turn(t.Context(), "<turn/>", func(tc brain.ToolCall) { ended = append(ended, tc) })
	if err != nil {
		t.Fatal(err)
	}
	if len(ended) != 1 || ended[0].Output != "Asked." || ended[0].Unfinished {
		t.Errorf("ended = %+v", ended)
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
	if !slices.Equal(res.MCP, []string{"orbit: failed"}) {
		t.Errorf("mcp = %q", res.MCP)
	}
	res, err = conv.Turn(t.Context(), "<turn/>", nil)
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
	args := strings.Join(calls[0].Args, " ")
	for _, want := range []string{"--permission-mode=bypassPermissions", "--append-system-prompt-file", "--strict-mcp-config",
		"--resume=prev-session", "--model=sonnet", "--setting-sources project", "--max-turns=40", "--mcp-config", "mcp__pulse"} {
		if !strings.Contains(args, want) {
			t.Errorf("args miss %s: %s", want, args)
		}
	}
	if strings.Contains(args, "secret") {
		t.Errorf("a secret on the command line: %s", args)
	}
	cfgDir := filepath.Join(root, ".claude-config")
	for name, want := range map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": "oauth-secret", "ORBIT_TOKEN": "orbit-secret", "CLAUDE_CONFIG_DIR": cfgDir} {
		if v, ok := calls[0].Getenv(name); !ok || v != want {
			t.Errorf("%s not passed", name)
		}
	}
	// The profile's files: the prompt, the servers and their deny rules;
	// no secret value in any file.
	for name, want := range map[string]string{"launch/system-prompt.md": "be a brain session",
		"launch/mcp.json": "${ORBIT_TOKEN}", "launch/settings.json": "mcp__orbit__delete_forever"} {
		b, err := os.ReadFile(filepath.Join(cfgDir, name))
		if err != nil || !strings.Contains(string(b), want) {
			t.Errorf("%s = %q %v", name, b, err)
		}
	}
	err = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		if err == nil && strings.Contains(string(b), "secret") {
			t.Errorf("%s holds a secret", p)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	want, _ := filepath.EvalSymlinks(filepath.Join(root, "01J_x"))
	if got, _ := filepath.EvalSymlinks(calls[0].Dir); got != want {
		t.Errorf("dir = %q, want %q", got, want)
	}
}

// TestCompactingIsSaid: claude's PreCompact hook reaches the caller while the
// turn runs.
func TestCompactingIsSaid(t *testing.T) {
	t.Parallel()
	fake, err := headlesstest.New(headlesstest.Script{
		headlesstest.Handshake(),
		headlesstest.Expect("user"),
		headlesstest.Request(`{"subtype":"hook_callback","callback_id":"hook_0","input":{"hook_event_name":"PreCompact","trigger":"auto"}}`),
		headlesstest.Expect("control_response"),
		headlesstest.Emit(headlesstest.Init(sid), headlesstest.Assistant("done"), result("0.01")),
		headlesstest.WaitEOF(),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer fake.Close()
	var compacting atomic.Int32
	eng := claude.New(claude.Config{WorkRoot: t.TempDir(), Options: []headless.Option{headless.WithBinary(fake.Path())}})
	conv, err := eng.Start(t.Context(), brain.StartSpec{Thread: "J1", Compacting: func() { compacting.Add(1) }})
	if err != nil {
		t.Fatal(err)
	}
	defer conv.Close()
	if _, err := conv.Turn(t.Context(), "<turn/>", nil); err != nil {
		t.Fatal(err)
	}
	if n := compacting.Load(); n != 1 {
		t.Errorf("compacting = %d", n)
	}
	if err := conv.Close(); err != nil {
		t.Fatal(err)
	}
	calls, err := fake.Calls()
	if err != nil {
		t.Fatal(err)
	}
	if in := fmt.Sprint(calls); !strings.Contains(in, "PreCompact") {
		t.Errorf("the hook is not registered: %s", in)
	}
}
