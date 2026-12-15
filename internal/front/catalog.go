// Package front is the assistant's voice: one long-lived model session per
// operator that answers on every source, hands work to the brain
// and passes their news on. docs/front.md describes it.
//
// Everything the Front knows about the world is data in a Catalog (sources,
// status, abilities, phrase lists, settings), loaded from the database; the
// prompt and the runtime's checks are both generated from it.
package front

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Modes a source carries in one direction.
const (
	Text   = "text"
	Speech = "speech"
)

// Routing modes.
const (
	// Declared: the model names every target.
	Declared = "declared"
	// Implied: the model names none and the Front picks them.
	Implied = "implied"
)

// Rules constrain the text of a reply, send or call opening on a source.
// Zero MaxWords or MaxSentences means no limit.
type Rules struct {
	MaxWords     int    `yaml:"max_words,omitempty" json:"max_words,omitempty"`
	MaxSentences int    `yaml:"max_sentences,omitempty" json:"max_sentences,omitempty"`
	Markdown     bool   `yaml:"markdown" json:"markdown"`
	Links        bool   `yaml:"links" json:"links"`
	Codes        bool   `yaml:"codes" json:"codes"`
	Notes        string `yaml:"notes,omitempty" json:"notes,omitempty"`
}

// Source is one way the operator and the assistant talk.
type Source struct {
	ID      string `yaml:"id" json:"id"`
	Channel string `yaml:"channel" json:"channel"`
	// Summary describes it for the prompt.
	Summary string `yaml:"summary" json:"summary"`
	In      string `yaml:"in" json:"in"`
	Out     string `yaml:"out" json:"out"`
	// Live sources (calls) can be used only while they are active.
	Live  bool  `yaml:"live,omitempty" json:"live,omitempty"`
	Rules Rules `yaml:"rules" json:"rules"`
	// BubbleMaxWords, when not zero, allows a <bubble> of at most this many
	// words inside a reply (the desktop speech bubble).
	BubbleMaxWords int `yaml:"bubble_max_words,omitempty" json:"bubble_max_words,omitempty"`
	// Companion is the text source that carries what this one can't (links,
	// detail), and takes over when a live source has ended.
	Companion string `yaml:"companion" json:"companion"`
}

// Spoken reports whether output on s is heard rather than read.
func (s Source) Spoken() bool { return s.Out == Speech }

// StatusValue is one value of a status field.
type StatusValue struct {
	Name string `yaml:"name" json:"name"`
	// Hint tells the model how to adapt; it goes into the prompt.
	Hint string `yaml:"hint" json:"hint"`
	// Avoid lists sources that don't fit outgoing messages.
	Avoid []string `yaml:"avoid,omitempty" json:"avoid,omitempty"`
	// DoNotDisturb means no calls and nothing spoken, unless a note's
	// urgency is high. The Front enforces it.
	DoNotDisturb bool `yaml:"do_not_disturb,omitempty" json:"do_not_disturb,omitempty"`
}

// StatusField is one field of the operator's status. A field without values
// is free-form.
type StatusField struct {
	Name string `yaml:"name" json:"name"`
	Doc  string `yaml:"doc" json:"doc"`
	// Expr computes the field from Pulse states and events (internal/status);
	// a field with one cannot be set directly.
	Expr   string        `yaml:"expr,omitempty" json:"expr,omitempty"`
	Values []StatusValue `yaml:"values,omitempty" json:"values,omitempty"`
}

// Ability is one kind of work the brain can do. The Front knows
// it without doing it.
type Ability struct {
	ID      string `yaml:"id" json:"id"`
	Summary string `yaml:"summary" json:"summary"`
	// Example is a task in plain words the Front might hand over.
	Example string `yaml:"example" json:"example"`
	// MCP narrows the brain's MCP servers for a session started for this
	// ability to these; empty leaves it every server available for the brain.
	MCP []string `yaml:"mcp,omitempty" json:"mcp,omitempty"`
}

// ServicesAbility is the ability WithServices adds.
const ServicesAbility = "services"

// Service is one of the operator's own services the brain reaches (an MCP
// server).
type Service struct {
	Name    string
	Summary string
}

// WithServices returns c with a services ability naming the brain's
// services, so the Front can hand over a request about one of them; c
// itself when there are none or an ability already has that id.
func (c Catalog) WithServices(svcs []Service) Catalog {
	if len(svcs) == 0 {
		return c
	}
	if _, ok := c.Ability(ServicesAbility); ok {
		return c
	}
	names := make([]string, len(svcs))
	for i, s := range svcs {
		names[i] = s.Name
		if s.Summary != "" {
			names[i] += " (" + s.Summary + ")"
		}
	}
	c.Abilities = append(slices.Clone(c.Abilities), Ability{ID: ServicesAbility,
		Summary: "the operator's own services: " + strings.Join(names, ", ") + ". Use one, check whether it works, or find out what it can do",
		Example: "check whether " + svcs[0].Name + " is working"})
	return c
}

// GeneralAbility is the ability WithGeneral adds: anything the brain can
// do that no other ability names.
const GeneralAbility = "general"

// WithGeneral returns c with the general ability last, so the Front hands
// over anything that needs doing: the brain is a Claude Code agent, and the
// other abilities only say what its services cover. c itself when an
// ability already has that id.
func (c Catalog) WithGeneral() Catalog {
	if _, ok := c.Ability(GeneralAbility); ok {
		return c
	}
	c.Abilities = append(slices.Clone(c.Abilities), Ability{ID: GeneralAbility,
		Summary: "anything else that needs doing on a computer: research, writing, files, code and scripts (a demo, a fix, a test run), " +
			"longer hands-on jobs done by a Claude Code worker, or a mix of the above",
		Example: "write a small demo script, run it and tell me how it went"})
	return c
}

// Phrase is a named pattern: something never to ask the operator for, or
// chatbot phrasing to avoid. The prompt shows the name; checks use the
// pattern.
type Phrase struct {
	Name    string `yaml:"name" json:"name"`
	Pattern string `yaml:"pattern,omitempty" json:"pattern,omitempty"`
	// SpokenOnly limits it to spoken sources.
	SpokenOnly bool `yaml:"spoken_only,omitempty" json:"spoken_only,omitempty"`
}

// NoteRoute picks where a note goes in implied routing: the first route
// whose When values all match the status wins. A route without When always
// matches.
type NoteRoute struct {
	When map[string]string `yaml:"when,omitempty" json:"when,omitempty"`
	To   string            `yaml:"to" json:"to"`
}

// Settings tune the Front.
type Settings struct {
	// Model is the session's model ("haiku", or a full model id).
	Model string `yaml:"model" json:"model"`
	// Routing is Declared or Implied.
	Routing string `yaml:"routing" json:"routing"`
	// Retries is how often a malformed answer is sent back.
	Retries int `yaml:"retries" json:"retries"`
	// QuietTo is where calls and spoken sends go instead while the operator
	// must not be disturbed.
	QuietTo string `yaml:"quiet_to" json:"quiet_to"`
	// CallVia is the source calls are made on.
	CallVia string `yaml:"call_via" json:"call_via"`
	// NoteRoutes pick a note's target in implied routing.
	NoteRoutes []NoteRoute `yaml:"note_routes" json:"note_routes"`
	// Bare runs the CLI with --bare (no injected account, directory or date
	// reminder). It needs ANTHROPIC_API_KEY: --bare never reads a
	// subscription login.
	Bare bool `yaml:"bare,omitempty" json:"bare,omitempty"`
	// MaxBudgetUSD caps one session's spend; 0 means no cap.
	MaxBudgetUSD float64 `yaml:"max_budget_usd,omitempty" json:"max_budget_usd,omitempty"`
	// SessionIdle replaces a session that had no turn for this long with a
	// fresh one, started at once so the next message doesn't wait for it;
	// 0 means DefaultSessionIdle.
	SessionIdle time.Duration `yaml:"session_idle,omitempty" json:"session_idle,omitempty"`
	// Checks are the live checks of each answer.
	Checks Checks `yaml:"checks,omitempty" json:"checks,omitzero"`
}

// DefaultSessionIdle is how long a session may go without a turn before it
// is replaced; the same as a conversation's quiet gap.
const DefaultSessionIdle = 30 * time.Minute

// Idle returns SessionIdle, or its default.
func (s Settings) Idle() time.Duration {
	if s.SessionIdle > 0 {
		return s.SessionIdle
	}
	return DefaultSessionIdle
}

// Catalog is everything configurable the Front knows.
type Catalog struct {
	Settings Settings
	// Prompt is the prompt template; empty means the built-in one.
	Prompt string
	// PromptRef names the stored version of Prompt ("front@3"), for the
	// session item; empty when it is not stored.
	PromptRef string
	Sources   []Source
	Status    []StatusField
	Abilities []Ability
	Unsayable []Phrase
	Register  []Phrase
}

// Source returns the source with id.
func (c Catalog) Source(id string) (Source, bool) {
	i := slices.IndexFunc(c.Sources, func(s Source) bool { return s.ID == id })
	if i < 0 {
		return Source{}, false
	}
	return c.Sources[i], true
}

// Ability returns the ability with id.
func (c Catalog) Ability(id string) (Ability, bool) {
	i := slices.IndexFunc(c.Abilities, func(a Ability) bool { return a.ID == id })
	if i < 0 {
		return Ability{}, false
	}
	return c.Abilities[i], true
}

func (c Catalog) field(name string) (StatusField, bool) {
	i := slices.IndexFunc(c.Status, func(f StatusField) bool { return f.Name == name })
	if i < 0 {
		return StatusField{}, false
	}
	return c.Status[i], true
}

// Validate reports every inconsistency in c.
func (c Catalog) Validate() error {
	var errs []error
	bad := func(format string, a ...any) { errs = append(errs, fmt.Errorf("front: "+format, a...)) }

	seen := map[string]bool{}
	for _, s := range c.Sources {
		switch {
		case s.ID == "":
			bad("a source has no id")
		case seen[s.ID]:
			bad("source %q is listed twice", s.ID)
		}
		seen[s.ID] = true
		if !slices.Contains([]string{Text, Speech}, s.In) || !slices.Contains([]string{Text, Speech}, s.Out) {
			bad("source %q: in and out must be %q or %q", s.ID, Text, Speech)
		}
	}
	textSource := func(id string) bool { s, ok := c.Source(id); return ok && !s.Spoken() && !s.Live }
	for _, s := range c.Sources {
		if !textSource(s.Companion) {
			bad("source %q: companion %q is not a text source that is always there", s.ID, s.Companion)
		}
	}
	if len(c.Sources) == 0 {
		bad("there are no sources")
	}

	st := c.Settings
	if st.Model == "" {
		bad("settings: model is required")
	}
	if st.Routing != Declared && st.Routing != Implied {
		bad("settings: routing must be %q or %q, not %q", Declared, Implied, st.Routing)
	}
	if st.Retries < 0 || st.Retries > 3 {
		bad("settings: retries must be 0 to 3")
	}
	if !validMode(st.Checks.Style) || !validMode(st.Checks.Leaks) {
		bad("settings: checks must be %q, %q or %q", CheckOff, CheckReport, CheckRetry)
	}
	if !textSource(st.QuietTo) {
		bad("settings: quiet_to %q is not a text source that is always there", st.QuietTo)
	}
	if s, ok := c.Source(st.CallVia); !ok || !s.Live || !s.Spoken() {
		bad("settings: call_via %q is not a live spoken source", st.CallVia)
	}
	for i, r := range st.NoteRoutes {
		if _, ok := c.Source(r.To); !ok {
			bad("settings: note route %d goes to unknown source %q", i+1, r.To)
		}
		if err := c.ValidateStatus(r.When); err != nil {
			bad("settings: note route %d: %v", i+1, err)
		}
	}
	if st.Routing == Implied && (len(st.NoteRoutes) == 0 || len(st.NoteRoutes[len(st.NoteRoutes)-1].When) != 0) {
		bad("settings: implied routing needs note routes ending with one without when")
	}

	fields := map[string]bool{}
	for _, f := range c.Status {
		if f.Name == "" || fields[f.Name] {
			bad("status field %q is empty or listed twice", f.Name)
		}
		fields[f.Name] = true
		values := map[string]bool{}
		for _, v := range f.Values {
			if v.Name == "" || values[v.Name] {
				bad("status %s: value %q is empty or listed twice", f.Name, v.Name)
			}
			values[v.Name] = true
			for _, a := range v.Avoid {
				if _, ok := c.Source(a); !ok {
					bad("status %s=%s: avoids unknown source %q", f.Name, v.Name, a)
				}
			}
		}
	}

	abilities := map[string]bool{}
	for _, a := range c.Abilities {
		if a.ID == "" || a.Summary == "" || abilities[a.ID] {
			bad("ability %q needs a unique id and a summary", a.ID)
		}
		abilities[a.ID] = true
	}
	for _, list := range [][]Phrase{c.Unsayable, c.Register} {
		for _, p := range list {
			if p.Name == "" {
				bad("a phrase has no name")
			}
			if _, err := regexp.Compile(p.Pattern); err != nil {
				bad("phrase %q: %v", p.Name, err)
			}
		}
	}
	return errors.Join(errs...)
}
