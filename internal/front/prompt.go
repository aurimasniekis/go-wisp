package front

import (
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"strings"
	"text/template"

	"github.com/aurimasniekis/go-wisp/internal/persona"
)

// DefaultPrompt is the built-in prompt template. It names the default
// sources in a few examples; a setup with other sources may want its own.
//
//go:embed prompt.md
var DefaultPrompt string

// RenderPrompt fills the catalog's prompt template (or the built-in one)
// with the sources, status, services and phrase lists, the merged persona
// p and the operator o.
func RenderPrompt(c Catalog, p persona.Persona, o persona.Operator) (string, error) {
	o = o.WithDefaults()
	if err := errors.Join(p.Validate(), o.Validate()); err != nil {
		return "", fmt.Errorf("front: %w", err)
	}
	text := c.Prompt
	if text == "" {
		text = DefaultPrompt
	}
	t, err := template.New("front").Option("missingkey=error").Parse(text)
	if err != nil {
		return "", fmt.Errorf("front: prompt template: %w", err)
	}
	var b bytes.Buffer
	err = t.Execute(&b, map[string]any{
		"Implied":      c.Settings.Routing == Implied,
		"CallVia":      c.Settings.CallVia,
		"Persona":      p,
		"Character":    p.Prompt(o),
		"Operator":     o,
		"SourceTable":  c.promptSources(),
		"StatusFields": c.promptStatus(),
		"Services":     c.promptServices(),
		"Unsayable":    c.promptUnsayable(),
		"Register":     c.promptRegister(),
	})
	if err != nil {
		return "", fmt.Errorf("front: prompt template: %w", err)
	}
	return b.String(), nil
}

func (c Catalog) promptSources() string {
	var b strings.Builder
	b.WriteString("| source | what it is | in → out | live | limit | markdown | links | codes | audio tags | notes |\n")
	b.WriteString("|---|---|---|---|---|---|---|---|---|---|\n")
	for _, s := range c.Sources {
		fmt.Fprintf(&b, "| `%s` | %s | %s → %s | %s | %s | %s | %s | %s | %s | %s |\n",
			s.ID, s.Summary, s.In, s.Out, yesNo(s.Live), limit(s), yesNo(s.Rules.Markdown),
			yesNo(s.Rules.Links), yesNo(s.Rules.Codes), yesNo(s.Spoken()), s.Rules.Notes)
	}
	return b.String()
}

func limit(s Source) string {
	var parts []string
	if s.Rules.MaxSentences > 0 {
		parts = append(parts, fmt.Sprintf("≤%d sentences", s.Rules.MaxSentences))
	}
	if s.Rules.MaxWords > 0 {
		parts = append(parts, fmt.Sprintf("≤%d words", s.Rules.MaxWords))
	}
	if s.BubbleMaxWords > 0 {
		parts = append(parts, fmt.Sprintf("bubble ≤%d words", s.BubbleMaxWords))
	}
	return strings.Join(parts, ", ")
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

func (c Catalog) promptServices() string {
	if len(c.Services) == 0 {
		return "none"
	}
	names := make([]string, len(c.Services))
	for i, s := range c.Services {
		names[i] = s.Name
		if s.Summary != "" {
			names[i] += " (" + s.Summary + ")"
		}
	}
	return strings.Join(names, ", ")
}

func (c Catalog) promptUnsayable() string {
	names := make([]string, len(c.Unsayable))
	for i, u := range c.Unsayable {
		names[i] = u.Name
	}
	return strings.Join(names, "; ")
}

func (c Catalog) promptRegister() string {
	var b strings.Builder
	for _, r := range c.Register {
		b.WriteString("  - " + r.Name + "\n")
	}
	return b.String()
}
