package tools_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/claude/settings"
	"gopkg.in/yaml.v3"

	"github.com/aurimasniekis/go-wisp/internal/tools"
)

const section = `
orbit:
  type: http
  url: https://orbit.example.com/mcp
  headers: {Authorization: "Bearer ${ORBIT_TOKEN}"}
  deny: [delete_forever, empty_trash]
music:
  type: http
  summary: Spotify playback
  url: ${MUSIC_URL:-https://music.example.com/mcp}
  timeout: 30000
local:
  command: /usr/bin/local-mcp
  args: [--token, "${LOCAL_TOKEN}"]
  env: {LEVEL: "${LOCAL_LEVEL:-info}"}
`

func parse(t *testing.T, src string) tools.Set {
	t.Helper()
	var set tools.Set
	if err := yaml.Unmarshal([]byte(src), &set); err != nil {
		t.Fatal(err)
	}
	return set
}

func TestSection(t *testing.T) {
	t.Parallel()
	set := parse(t, section)
	if err := set.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := set.Names(); !reflect.DeepEqual(got, []string{"local", "music", "orbit"}) {
		t.Errorf("names = %q", got)
	}
	o := set["orbit"]
	if o.Def.Type != settings.TransportHTTP || o.Def.Headers["Authorization"] != "Bearer ${ORBIT_TOKEN}" || len(o.Deny) != 2 {
		t.Errorf("orbit = %+v", o)
	}
	if set["music"].Def.Timeout != 30000 || set["music"].Summary != "Spotify playback" || set["local"].Def.Args[1] != "${LOCAL_TOKEN}" {
		t.Errorf("music %+v local %+v", set["music"], set["local"])
	}

	// The database stores the section as JSON.
	b, err := json.Marshal(set)
	if err != nil {
		t.Fatal(err)
	}
	var back tools.Set
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back, set) {
		t.Errorf("round trip:\n got %+v\nwant %+v", back, set)
	}
}

func TestValidate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, src, want string }{
		{"typo", "a: {type: http, url: https://x, header: {A: b}}", `unknown key "header"`},
		{"no url", "a: {type: http}", "url"},
		{"stdio without command", "a: {args: [x]}", "command"},
		{"bad name", "a.b: {type: http, url: https://x}", "a.b"},
		{"empty deny", `a: {type: http, url: https://x, deny: [""]}`, "is not a tool name"},
		{"deny with space", `a: {type: http, url: https://x, deny: ["x y"]}`, "is not a tool name"},
		{"bad reference", `a: {type: http, url: https://x, headers: {A: "Bearer ${1X}"}}`, `"${1X}"`},
		{"unclosed reference", `a: {type: http, url: "https://x/${HOST"}`, `"${HOST"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := parse(t, tc.src).Validate()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestCheck(t *testing.T) {
	t.Parallel()
	set := parse(t, section)
	if err := set.Check("brain", []string{"orbit", "music"}); err != nil {
		t.Error(err)
	}
	err := set.Check("brain", []string{"orbit", "calendar", "orbit"})
	if err == nil || !strings.Contains(err.Error(), `"calendar", which doesn't exist`) || !strings.Contains(err.Error(), `"orbit" twice`) {
		t.Errorf("err = %v", err)
	}
}

func TestProfile(t *testing.T) {
	t.Parallel()
	set := parse(t, section)
	env := map[string]string{"ORBIT_TOKEN": "orbit-secret", "LOCAL_TOKEN": "local-secret", "UNRELATED": "x"}
	p, err := set.Profile([]string{"orbit", "music", "local"}, func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	if !p.StrictMCP || len(p.MCP.Servers) != 3 {
		t.Errorf("mcp = %+v strict %v", p.MCP, p.StrictMCP)
	}
	// Only referenced variables with a value; defaults are left to Claude Code.
	if !reflect.DeepEqual(p.SecretEnv, settings.Secrets{"ORBIT_TOKEN": "orbit-secret", "LOCAL_TOKEN": "local-secret"}) {
		t.Errorf("secrets = %v", p.SecretEnv)
	}
	want := []settings.PermissionRule{"mcp__orbit__delete_forever", "mcp__orbit__empty_trash"}
	if p.Session == nil || !reflect.DeepEqual(p.Session.Permissions.Deny, want) {
		t.Errorf("session = %+v", p.Session)
	}

	// The profile renders: the servers go to --mcp-config, the secrets to
	// the launch's secret environment only, never into a file.
	b, err := p.Render(settings.Layout{ConfigDir: "/work/.claude-config"})
	if err != nil {
		t.Fatal(err)
	}
	if b.Launch.SecretEnv["ORBIT_TOKEN"] != "orbit-secret" {
		t.Error("secret not in the launch")
	}
	for name, f := range b.Config.All() {
		if strings.Contains(string(f.Data), "secret") {
			t.Errorf("%s holds a secret value", name)
		}
	}
	mcp, err := b.Config.ReadFile("launch/mcp.json")
	if err != nil || !strings.Contains(string(mcp), "${ORBIT_TOKEN}") {
		t.Errorf("launch/mcp.json = %s %v", mcp, err)
	}

	// No servers: strict, so that a session gets none but its own.
	p, err = set.Profile(nil, func(string) string { return "" })
	if err != nil || !p.StrictMCP || len(p.MCP.Servers) != 0 || p.Session != nil {
		t.Errorf("empty profile = %+v %v", p, err)
	}
}

func TestProfileErrors(t *testing.T) {
	t.Parallel()
	set := parse(t, section)
	_, err := set.Profile([]string{"orbit", "local"}, func(string) string { return "" })
	if err == nil || !strings.Contains(err.Error(), `"orbit" needs ORBIT_TOKEN`) || !strings.Contains(err.Error(), `"local" needs LOCAL_TOKEN`) {
		t.Errorf("err = %v", err)
	}
	if strings.Contains(err.Error(), "LOCAL_LEVEL") {
		t.Errorf("a reference with a default is required: %v", err)
	}
	if _, err := set.Profile([]string{"calendar"}, func(string) string { return "x" }); err == nil {
		t.Error("unknown server accepted")
	}
}

func TestResolved(t *testing.T) {
	s := tools.Server{Def: settings.MCPServer{Type: settings.TransportHTTP, URL: "https://${HOST:-pulse.example.com}/mcp",
		Headers: map[string]string{"Authorization": "Bearer ${TOKEN}"}, Args: []string{"--x=${TOKEN}"}}}
	env := map[string]string{"TOKEN": "t0k"}
	d, err := s.Resolved(func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	if d.URL != "https://pulse.example.com/mcp" || d.Headers["Authorization"] != "Bearer t0k" || d.Args[0] != "--x=t0k" {
		t.Errorf("resolved %+v", d)
	}
	if s.Def.Headers["Authorization"] != "Bearer ${TOKEN}" {
		t.Error("the definition itself changed")
	}
	if _, err := s.Resolved(func(string) string { return "" }); err == nil || !strings.Contains(err.Error(), "TOKEN") {
		t.Errorf("a missing secret: %v", err)
	}
}
