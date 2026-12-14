package front

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// Status is the operator's status: field name → value. Missing fields are
// unknown.
type Status map[string]string

// Equal reports whether s and o hold the same values.
func (s Status) Equal(o Status) bool { return maps.Equal(s, o) }

// ValidateStatus reports unknown fields and values.
func (c Catalog) ValidateStatus(s Status) error {
	for _, k := range slices.Sorted(maps.Keys(s)) {
		f, ok := c.field(k)
		if !ok {
			return fmt.Errorf("unknown status field %q", k)
		}
		if len(f.Values) > 0 && !slices.ContainsFunc(f.Values, func(v StatusValue) bool { return v.Name == s[k] }) {
			return fmt.Errorf("unknown status value %s=%q", k, s[k])
		}
	}
	return nil
}

// active returns the definitions of the values in s, in field order.
func (c Catalog) active(s Status) []StatusValue {
	var out []StatusValue
	for _, f := range c.Status {
		for _, v := range f.Values {
			if s[f.Name] == v.Name {
				out = append(out, v)
			}
		}
	}
	return out
}

// disturbs reports whether a block of kind on target intrudes on an operator
// who must not be disturbed: a call, or anything spoken. High urgency is the
// only exception.
func (c Catalog) disturbs(s Status, kind, target, urgency string) (bool, string) {
	if urgency == "high" {
		return false, ""
	}
	src, _ := c.Source(target)
	for _, v := range c.active(s) {
		switch {
		case !v.DoNotDisturb:
		case kind == KindCall:
			return true, "a call while " + v.Name
		case src.Spoken() || slices.Contains(v.Avoid, target):
			return true, target + " while " + v.Name
		}
	}
	return false, ""
}

// noteTarget is where a note goes in implied routing.
func (c Catalog) noteTarget(s Status) string {
	for _, r := range c.Settings.NoteRoutes {
		match := true
		for k, v := range r.When {
			if s[k] != v {
				match = false
			}
		}
		if match {
			return r.To
		}
	}
	return c.Settings.QuietTo
}

// promptStatus renders the status fields for the prompt.
func (c Catalog) promptStatus() string {
	var b strings.Builder
	for _, f := range c.Status {
		fmt.Fprintf(&b, "- `%s`: %s\n", f.Name, f.Doc)
		for _, v := range f.Values {
			fmt.Fprintf(&b, "  - `%s`: %s\n", v.Name, v.Hint)
		}
	}
	return b.String()
}
