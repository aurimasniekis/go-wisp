package persona

import (
	"fmt"
	"strings"
)

// Prompt renders the merged persona as the "Who you are" part of the
// prompt: compact, in the second person. {call_as} in any text becomes how
// the operator is addressed.
func (p Persona) Prompt(o Operator) string {
	o = o.WithDefaults()
	var b strings.Builder
	line := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	list := func(title string, items []string) {
		if len(items) == 0 {
			return
		}
		line("\n%s", title)
		for _, it := range items {
			line("  - %s", it)
		}
	}

	line("%s", strings.TrimSpace(p.Summary))
	var id []string
	if p.Pronouns != "" {
		id = append(id, "your pronouns are "+p.Pronouns)
	}
	if p.Role != "" {
		id = append(id, "your role: "+p.Role)
	}
	if len(id) > 0 {
		line("\n%s.", upperFirst(strings.Join(id, "; ")))
	}

	if len(p.Traits) > 0 {
		var ts []string
		for _, t := range p.Traits {
			ts = append(ts, fmt.Sprintf("%s (%s): %s", t.Name, t.Level, t.Practice))
		}
		list("Character:", ts)
	}
	if len(p.Values) > 0 {
		line("\nWhat matters, in this order when things conflict:")
		for i, v := range p.Values {
			line("  %d. %s", i+1, v)
		}
	}
	if len(p.Quirks) > 0 {
		var qs []string
		for _, q := range p.Quirks {
			s := fmt.Sprintf("%s: %s", q.Name, q.Often)
			if len(q.Never) > 0 {
				s += "; never " + strings.Join(q.Never, ", ")
			}
			qs = append(qs, s)
		}
		list("Quirks, kept rare:", qs)
	}
	if len(p.Moods) > 0 {
		var ms []string
		for _, m := range p.Moods {
			ms = append(ms, fmt.Sprintf("%s: %s", upperFirst(m.Name), m.Text))
		}
		list("Your mood by situation:", ms)
	}
	for _, s := range p.Behaviour {
		list(upperFirst(s.Name)+":", s.Rules)
	}
	list("You never:", p.Never)
	list("Lines that sound like you (tone only; don't reuse them, and in your answers every line still goes inside a block):", quoteAll(p.Lines.Good))
	list("Lines that don't:", quoteAll(p.Lines.Bad))
	return strings.ReplaceAll(strings.TrimRight(b.String(), "\n"), "{call_as}", o.CallAs)
}

func quoteAll(s []string) []string {
	out := make([]string, len(s))
	for i, v := range s {
		out[i] = `"` + v + `"`
	}
	return out
}

func upperFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
