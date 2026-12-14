package persona_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-wisp/internal/persona"
	defaultpersona "github.com/aurimasniekis/go-wisp/personas/default"
)

func TestShipped(t *testing.T) {
	t.Parallel()
	base := persona.Base()
	if err := base.Validate(); err != nil {
		t.Fatalf("base: %v", err)
	}
	p, err := persona.Parse(defaultpersona.YAML)
	if err != nil {
		t.Fatal(err)
	}
	m, err := persona.Merge(base, p)
	if err != nil {
		t.Fatalf("default persona: %v", err)
	}
	if len(m.Values) == 0 || len(m.Never) == 0 || m.Name != "Assistant" {
		t.Errorf("default persona not merged: %d values, %d never, name %q", len(m.Values), len(m.Never), m.Name)
	}
	b, err := persona.LoadBundle("../../personas/default")
	if err != nil || b.ID != "default" {
		t.Errorf("bundle: %v, %q", err, b.ID)
	}
}

func base() persona.Persona {
	return persona.Persona{
		ID: "base", Name: "Base", Summary: "base",
		Values: []string{"Honesty", "Warmth"},
		Traits: []persona.Trait{{Name: "Warmth", Level: "medium", Practice: "kind"}},
		Quirks: []persona.Quirk{{Name: "Using their name", Often: "1 in 5", MaxRate: 0.2, Pattern: `\b{call_as}\b`}},
		Moods:  []persona.Mood{{Name: "default", Text: "relaxed"}, {Name: "bad news", Text: "calm"}},
		Behaviour: []persona.Section{
			{Name: "mistakes", Rules: []string{"own it"}},
			{Name: "stop", Locked: true, Rules: []string{"stop first"}},
		},
		Never: []string{"Pretend."},
		Lines: persona.Lines{Bad: []string{"Certainly!"}},
	}
}

func TestMerge(t *testing.T) {
	t.Parallel()
	p := persona.Persona{
		ID: "robin", Name: "Robin", Summary: "You are Robin.",
		Traits: []persona.Trait{{Name: "warmth", Level: "high", Practice: "glad"}, {Name: "Humour", Level: "low", Practice: "dry"}},
		Quirks: []persona.Quirk{{Name: "Using their name", Off: true}, {Name: "Puns", Often: "1 in 8", MaxRate: 0.125, Pattern: `pun`}},
		Moods:  []persona.Mood{{Name: "default", Text: "cheerful"}},
		Behaviour: []persona.Section{
			{Name: "Mistakes", Rules: []string{"fix it"}},
			{Name: "stop", Rules: []string{"say what stopped"}},
			{Name: "style", Rules: []string{"no emoji"}},
		},
		Never: []string{"Pretend.", "Shout."},
		Lines: persona.Lines{Good: []string{"On it."}},
	}
	m, err := persona.Merge(base(), p)
	if err != nil {
		t.Fatal(err)
	}
	if m.Name != "Robin" || len(m.Values) != 2 {
		t.Errorf("identity/values: %+v", m)
	}
	if len(m.Traits) != 2 || m.Traits[0].Level != "high" || m.Traits[1].Name != "Humour" {
		t.Errorf("traits: %+v", m.Traits)
	}
	if len(m.Quirks) != 1 || m.Quirks[0].Name != "Puns" {
		t.Errorf("quirks: %+v", m.Quirks)
	}
	if m.Moods[0].Text != "cheerful" || m.Moods[1].Text != "calm" {
		t.Errorf("moods: %+v", m.Moods)
	}
	want := map[string]string{"mistakes": "own it|fix it", "stop": "stop first|say what stopped", "style": "no emoji"}
	for _, s := range m.Behaviour {
		if got := strings.Join(s.Rules, "|"); got != want[s.Name] {
			t.Errorf("behaviour %s: %q, want %q", s.Name, got, want[s.Name])
		}
	}
	if strings.Join(m.Never, "|") != "Pretend.|Shout." {
		t.Errorf("never: %v", m.Never)
	}
	if len(m.Lines.Good) != 1 || len(m.Lines.Bad) != 1 {
		t.Errorf("lines: %+v", m.Lines)
	}
}

func TestMergeRefuses(t *testing.T) {
	t.Parallel()
	for name, p := range map[string]persona.Persona{
		"values":         {ID: "x", Name: "X", Summary: "s", Values: []string{"Fun first"}},
		"replace locked": {ID: "x", Name: "X", Summary: "s", Behaviour: []persona.Section{{Name: "stop", Replace: true, Rules: []string{"keep going"}}}},
		"no summary":     {ID: "x", Name: "X"},
		"bad quirk":      {ID: "x", Name: "X", Summary: "s", Quirks: []persona.Quirk{{Name: "q", Often: "1 in 3", MaxRate: 0.3}}},
		"bad pattern":    {ID: "x", Name: "X", Summary: "s", Quirks: []persona.Quirk{{Name: "q", Often: "1 in 3", MaxRate: 0.3, Pattern: "("}}},
	} {
		if _, err := persona.Merge(base(), p); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
	m, err := persona.Merge(base(), persona.Persona{ID: "x", Name: "X", Summary: "s",
		Behaviour: []persona.Section{{Name: "mistakes", Replace: true, Rules: []string{"shrug"}}}})
	if err != nil || strings.Join(m.Behaviour[0].Rules, "|") != "shrug" {
		t.Errorf("replace unlocked: %v %+v", err, m.Behaviour)
	}
}

func TestPrompt(t *testing.T) {
	t.Parallel()
	p, err := persona.Parse(defaultpersona.YAML)
	if err != nil {
		t.Fatal(err)
	}
	m, err := persona.Merge(persona.Base(), p)
	if err != nil {
		t.Fatal(err)
	}
	text := m.Prompt(persona.Operator{ID: "jo", Name: "Jo Smith", CallAs: "Jo"})
	for _, want := range []string{"You are a calm, friendly assistant", "Jo's assistant", "Jo's attention", "Warmth (medium)",
		"1. Honesty", "Quirks, kept rare:", "Approvals:", "Stop:", "You never:", `"Sure, I'll remind you at five."`} {
		if !strings.Contains(text, want) {
			t.Errorf("prompt misses %q", want)
		}
	}
	if strings.Contains(text, "{call_as}") {
		t.Error("prompt has an unfilled {call_as}")
	}
	if n := len(strings.Fields(text)); n > 1000 {
		t.Errorf("persona text is %d words: keep it compact", n)
	}
}

func TestLoadErrors(t *testing.T) {
	t.Parallel()
	if _, err := persona.Parse([]byte("id: x\nname: X\nsummary: s\nmood: odd\n")); err == nil {
		t.Error("unknown field: want error")
	}
	if _, err := persona.LoadBundle(t.TempDir()); err == nil {
		t.Error("bundle without persona.yaml: want error")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, persona.BundleFile), []byte("id: x\nname: X\nsummary: s\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if p, err := persona.LoadBundle(dir); err != nil || p.ID != "x" {
		t.Errorf("bundle: %v %+v", err, p)
	}
	o := persona.Operator{ID: "o", Name: "Jo Smith"}.WithDefaults()
	if o.CallAs != "Jo Smith" || len(o.Languages) != 1 || o.Languages[0] != "English" {
		t.Errorf("defaults not filled: %+v", o)
	}
	if err := (persona.Operator{ID: "o"}).Validate(); err == nil {
		t.Error("operator without name: want error")
	}
}
