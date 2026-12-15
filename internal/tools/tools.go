// Package tools is the setup's mcp section: the operator's MCP servers, by
// name. Each Claude Code launch the service makes (brain sessions, and later
// workers) names the servers it gets, and receives them through a go-x
// claude/settings profile ("MCP servers" in docs/brain.md).
//
// Secrets are never part of the setup: a definition refers to them as ${NAME}
// (or ${NAME:-default}), and their values come from the service's environment
// when a launch's profile is built. Claude Code expands the references.
package tools

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/aurimasniekis/go-x/claude/settings"
	"gopkg.in/yaml.v3"
)

// Server is one MCP server: a Claude Code server definition and the tools no
// session may call.
type Server struct {
	// Def is the definition as Claude Code reads it.
	Def settings.MCPServer
	// Deny lists tools of the server, by their own name (delete_item, not
	// mcp__orbit__delete_item), that launches are denied.
	Deny []string
	// Summary says what the service is, for the assistant ("Spotify
	// playback and listening history"); not Claude Code's.
	Summary string
	// For names who may use the server: ForBrain, ForWorkers.
	For []string
}

// Who may use a server (Server.For).
const (
	ForBrain   = "brain"
	ForWorkers = "workers"
)

// Uses lists every Server.For value.
var Uses = []string{ForBrain, ForWorkers}

// For names the servers for who, sorted.
func (set Set) For(who string) []string {
	var out []string
	for _, name := range set.Names() {
		if slices.Contains(set[name].For, who) {
			out = append(out, name)
		}
	}
	return out
}

// Allow returns set with who added to the named servers' For (a copy;
// set is not changed). Unknown names are left for Check to report.
func (set Set) Allow(who string, names []string) Set {
	out := maps.Clone(set)
	for _, n := range names {
		s, ok := out[n]
		if !ok || slices.Contains(s.For, who) {
			continue
		}
		s.For = append(slices.Clone(s.For), who)
		out[n] = s
	}
	return out
}

// Set is the mcp section: servers by name.
type Set map[string]Server

const (
	denyKey    = "deny"
	summaryKey = "summary"
	forKey     = "for"
)

// UnmarshalYAML reads a server: the definition's keys plus deny, summary and for.
func (s *Server) UnmarshalYAML(n *yaml.Node) error {
	var m map[string]any
	if err := n.Decode(&m); err != nil {
		return err
	}
	b, err := json.Marshal(m)
	if err != nil {
		return fmt.Errorf("mcp server: %w", err)
	}
	return s.UnmarshalJSON(b)
}

// MarshalJSON writes the definition's keys plus deny, summary and for.
func (s Server) MarshalJSON() ([]byte, error) {
	b, err := json.Marshal(s.Def)
	if err != nil || len(s.Deny) == 0 && s.Summary == "" && len(s.For) == 0 {
		return b, err
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	if len(s.Deny) > 0 {
		if m[denyKey], err = json.Marshal(s.Deny); err != nil {
			return nil, err
		}
	}
	if s.Summary != "" {
		if m[summaryKey], err = json.Marshal(s.Summary); err != nil {
			return nil, err
		}
	}
	if len(s.For) > 0 {
		if m[forKey], err = json.Marshal(s.For); err != nil {
			return nil, err
		}
	}
	return json.Marshal(m)
}

// UnmarshalJSON reads what MarshalJSON writes.
func (s *Server) UnmarshalJSON(b []byte) error {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		return fmt.Errorf("mcp server: %w", err)
	}
	*s = Server{}
	if raw, ok := m[denyKey]; ok {
		if err := json.Unmarshal(raw, &s.Deny); err != nil {
			return fmt.Errorf("mcp server: deny: %w", err)
		}
		delete(m, denyKey)
	}
	if raw, ok := m[summaryKey]; ok {
		if err := json.Unmarshal(raw, &s.Summary); err != nil {
			return fmt.Errorf("mcp server: summary: %w", err)
		}
		delete(m, summaryKey)
	}
	if raw, ok := m[forKey]; ok {
		if err := json.Unmarshal(raw, &s.For); err != nil {
			return fmt.Errorf("mcp server: for: %w", err)
		}
		delete(m, forKey)
	}
	rest, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return json.Unmarshal(rest, &s.Def)
}

// Names returns the server names, sorted.
func (set Set) Names() []string {
	return slices.Sorted(maps.Keys(set))
}

// Validate reports every problem: names and definitions Claude Code would
// refuse, keys it does not know (a typo would otherwise be dropped), bad
// deny entries and malformed secret references.
func (set Set) Validate() error {
	var errs []error
	cfg := settings.MCPConfig{Servers: map[string]settings.MCPServer{}}
	for _, name := range set.Names() {
		s := set[name]
		cfg.Servers[name] = s.Def
		for _, k := range slices.Sorted(maps.Keys(s.Def.Extra)) {
			errs = append(errs, fmt.Errorf("mcp: server %q: unknown key %q", name, k))
		}
		for _, who := range s.For {
			if !slices.Contains(Uses, who) {
				errs = append(errs, fmt.Errorf("mcp: server %q: for %q: one of %s", name, who, strings.Join(Uses, ", ")))
			}
		}
		for _, tool := range s.Deny {
			if _, err := settings.ParsePermissionRule(rule(name, tool)); err != nil || tool == "" {
				errs = append(errs, fmt.Errorf("mcp: server %q: deny %q is not a tool name", name, tool))
			}
		}
		for _, v := range s.texts() {
			if bad := badRef(v); bad != "" {
				errs = append(errs, fmt.Errorf("mcp: server %q: %q is not a ${NAME} or ${NAME:-default} reference", name, bad))
			}
		}
	}
	if err := cfg.Validate(); err != nil {
		errs = append(errs, fmt.Errorf("mcp: %w", err))
	}
	return errors.Join(errs...)
}

// Check reports the names that are not in set, as used by section (its
// name in the message: "the brain settings", say).
func (set Set) Check(section string, names []string) error {
	var errs []error
	seen := map[string]bool{}
	for _, n := range names {
		if _, ok := set[n]; !ok {
			errs = append(errs, fmt.Errorf("%s use MCP server %q, which doesn't exist: take it out there first, or add the server", section, n))
		}
		if seen[n] {
			errs = append(errs, fmt.Errorf("%s list MCP server %q twice", section, n))
		}
		seen[n] = true
	}
	return errors.Join(errs...)
}

// Profile returns the part of a launch's profile that gives it the named
// servers: their MCP configuration, strict, so that no other configuration
// adds servers; deny rules for their deny lists, in the session settings;
// and the values of the secrets they refer to, taken from getenv. A reference
// without a value and without a default is an error naming the variable,
// never its value.
func (set Set) Profile(names []string, getenv func(string) string) (settings.Profile, error) {
	p := settings.Profile{StrictMCP: true}
	if err := set.Check("the launch's servers", names); err != nil {
		return p, err
	}
	var deny []settings.PermissionRule
	var errs []error
	for _, name := range names {
		s := set[name]
		if p.MCP.Servers == nil {
			p.MCP.Servers = map[string]settings.MCPServer{}
		}
		p.MCP.Servers[name] = s.Def
		for _, tool := range s.Deny {
			deny = append(deny, settings.PermissionRule(rule(name, tool)))
		}
		for _, r := range s.refs() {
			v := getenv(r.name)
			switch {
			case v != "":
				if p.SecretEnv == nil {
					p.SecretEnv = settings.Secrets{}
				}
				p.SecretEnv[r.name] = v
			case !r.hasDefault:
				errs = append(errs, fmt.Errorf("mcp server %q needs %s in the environment", name, r.name))
			}
		}
	}
	if len(deny) > 0 {
		p.Session = &settings.Settings{Permissions: &settings.Permissions{Deny: deny}}
	}
	return p, errors.Join(errs...)
}

func rule(server, tool string) string { return "mcp__" + server + "__" + tool }

var (
	ref     = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)(:-[^}]*)?\}`)
	wellRef = regexp.MustCompile(`^\$\{[A-Za-z_][A-Za-z0-9_]*(:-[^}]*)?\}`)
)

// badRef returns the first "${" in v that does not start a well-formed
// reference, up to its closing brace or the end, or "".
func badRef(v string) string {
	for i := strings.Index(v, "${"); i >= 0; {
		if !wellRef.MatchString(v[i:]) {
			rest := v[i:]
			if j := strings.IndexByte(rest, '}'); j >= 0 {
				return rest[:j+1]
			}
			return rest
		}
		next := strings.Index(v[i+2:], "${")
		if next < 0 {
			break
		}
		i += 2 + next
	}
	return ""
}

type secretRef struct {
	name       string
	hasDefault bool
}

// texts returns the values Claude Code expands references in.
func (s Server) texts() []string {
	d := s.Def
	out := append([]string{d.Command, d.URL}, d.Args...)
	for _, k := range slices.Sorted(maps.Keys(d.Env)) {
		out = append(out, d.Env[k])
	}
	for _, k := range slices.Sorted(maps.Keys(d.Headers)) {
		out = append(out, d.Headers[k])
	}
	return out
}

// Secrets names the secrets s refers to, each once, in order.
func (s Server) Secrets() []string {
	var out []string
	for _, r := range s.refs() {
		out = append(out, r.name)
	}
	return out
}

// refs returns the references in s, each name once; a name counts as having a
// default only if every reference to it has one.
func (s Server) refs() []secretRef {
	all := map[string]bool{}
	for _, v := range s.texts() {
		for _, m := range ref.FindAllStringSubmatch(v, -1) {
			def, seen := all[m[1]]
			all[m[1]] = m[2] != "" && (!seen || def)
		}
	}
	out := make([]secretRef, 0, len(all))
	for n, d := range all {
		out = append(out, secretRef{n, d})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out
}

// Resolved returns s's definition with every secret reference replaced by
// its value from getenv (or its default): for a client in this process,
// where Claude Code's own expansion does not run. A reference without a
// value or default is an error naming the variable, never a value.
func (s Server) Resolved(getenv func(string) string) (settings.MCPServer, error) {
	var errs []error
	expand := func(v string) string {
		return ref.ReplaceAllStringFunc(v, func(m string) string {
			sub := ref.FindStringSubmatch(m)
			if val := getenv(sub[1]); val != "" {
				return val
			}
			if sub[2] != "" {
				return strings.TrimPrefix(sub[2], ":-")
			}
			errs = append(errs, fmt.Errorf("mcp server needs %s in the environment", sub[1]))
			return ""
		})
	}
	d := s.Def
	d.Command, d.URL = expand(d.Command), expand(d.URL)
	d.Args = slices.Clone(d.Args)
	for i, a := range d.Args {
		d.Args[i] = expand(a)
	}
	if d.Env != nil {
		env := make(map[string]string, len(d.Env))
		for k, v := range d.Env {
			env[k] = expand(v)
		}
		d.Env = env
	}
	if d.Headers != nil {
		h := make(map[string]string, len(d.Headers))
		for k, v := range d.Headers {
			h[k] = expand(v)
		}
		d.Headers = h
	}
	return d, errors.Join(errs...)
}
