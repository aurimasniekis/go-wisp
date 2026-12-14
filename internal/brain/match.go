package brain

import (
	"fmt"
	"strings"
)

// Match reports whether a NATS subject pattern matches subject: tokens
// split on ".", "*" matches one token and a final ">" matches one or more.
func Match(pattern, subject string) bool {
	p, s := strings.Split(pattern, "."), strings.Split(subject, ".")
	for i, tok := range p {
		if tok == ">" {
			return i == len(p)-1 && len(s) > i
		}
		if i >= len(s) || tok != "*" && tok != s[i] {
			return false
		}
	}
	return len(p) == len(s)
}

// Filter matches an event's data: every key must be present with the given
// value, compared as text. Keys may be dotted paths into nested objects.
type Filter map[string]string

// Matches reports whether e passes the filter.
func (f Filter) Matches(e Event) bool {
	for k, want := range f {
		v, ok := lookup(e.Data, k)
		if !ok || text(v) != want {
			return false
		}
	}
	return true
}

func lookup(m map[string]any, path string) (any, bool) {
	var cur any = m
	for _, k := range strings.Split(path, ".") {
		obj, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		if cur, ok = obj[k]; !ok {
			return nil, false
		}
	}
	return cur, true
}

func text(v any) string {
	switch v := v.(type) {
	case string:
		return v
	case nil:
		return ""
	default:
		return fmt.Sprint(v)
	}
}

// condMatch evaluates a state condition on a change from old to cur:
// "changed", "= v" (or just "v"): it became v, "!= v": it left v.
func condMatch(cond, old, cur string) bool {
	c := strings.TrimSpace(cond)
	switch {
	case c == "" || c == "changed":
		return old != cur
	case strings.HasPrefix(c, "!="):
		v := strings.TrimSpace(c[2:])
		return cur != v && old == v
	case strings.HasPrefix(c, "="):
		v := strings.TrimSpace(c[1:])
		return cur == v && old != v
	default:
		return cur == c && old != c
	}
}

func checkCond(cond string) error {
	c := strings.TrimSpace(cond)
	if (strings.HasPrefix(c, "!=") && strings.TrimSpace(c[2:]) == "") || c == "=" {
		return fmt.Errorf("condition %q: no value", cond)
	}
	return nil
}
