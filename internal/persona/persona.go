// Package persona holds the two people in a conversation that change per
// deployment: who the assistant is (Persona) and who it talks to (Operator).
//
// A persona is layered: the project's base personality (base.yaml: values,
// behaviour defaults, the never list) plus one persona from a bundle
// (identity, traits, quirks, moods, lines). Merge combines them; the core
// rules in the Front's prompt template sit above both and no persona changes
// them.
package persona

import (
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

//go:embed base.yaml
var baseYAML []byte

// BundleFile is the persona file inside a bundle directory.
const BundleFile = "persona.yaml"

// Persona is a base personality, a persona file, or the merge of both.
type Persona struct {
	ID string `yaml:"id" json:"id"`
	// Name is what the persona calls itself.
	Name     string `yaml:"name" json:"name"`
	Pronouns string `yaml:"pronouns" json:"pronouns,omitempty"`
	// Role is a short line ("the operator's assistant").
	Role string `yaml:"role" json:"role,omitempty"`
	// Summary says who the persona is, in one paragraph.
	Summary string `yaml:"summary" json:"summary"`
	// Values are ordered by priority when they conflict. Base only: every
	// persona shares them.
	Values []string `yaml:"values" json:"values,omitempty"`
	Traits []Trait  `yaml:"traits" json:"traits,omitempty"`
	Quirks []Quirk  `yaml:"quirks" json:"quirks,omitempty"`
	Moods  []Mood   `yaml:"moods" json:"moods,omitempty"`
	// Behaviour holds named rule sections ("reporting", "mistakes").
	Behaviour []Section `yaml:"behaviour" json:"behaviour,omitempty"`
	// Never lists what the persona never does. A persona adds to the base
	// list; it can't remove from it.
	Never []string `yaml:"never" json:"never,omitempty"`
	Lines Lines    `yaml:"lines" json:"lines"`
}

// Trait is one dial of the character.
type Trait struct {
	Name     string `yaml:"name" json:"name"`
	Level    string `yaml:"level" json:"level"`
	Practice string `yaml:"practice" json:"practice"`
}

// Quirk is a recurring habit that must stay rare.
type Quirk struct {
	Name string `yaml:"name" json:"name"`
	// Often is the limit in words ("at most about 1 reply in 8").
	Often string `yaml:"often" json:"often"`
	// MaxRate is the same limit as a share of outgoing blocks, for
	// measuring. 0 means not measured.
	MaxRate float64 `yaml:"max_rate" json:"max_rate,omitempty"`
	// Pattern finds the quirk in a block (case-insensitive); "{call_as}"
	// stands for how the operator is addressed.
	Pattern string `yaml:"pattern" json:"pattern,omitempty"`
	// Never lists when the quirk must not show up.
	Never []string `yaml:"never" json:"never,omitempty"`
	// Off drops an inherited quirk.
	Off bool `yaml:"off" json:"off,omitempty"`
}

// Mood is how the persona sounds in one situation.
type Mood struct {
	Name string `yaml:"name" json:"name"`
	Text string `yaml:"text" json:"text"`
}

// Section is a named group of behaviour rules.
type Section struct {
	Name string `yaml:"name" json:"name"`
	// Locked sections (in the base) can be added to, never replaced.
	Locked bool `yaml:"locked" json:"locked,omitempty"`
	// Replace, in a persona, swaps the base rules instead of adding.
	Replace bool     `yaml:"replace" json:"replace,omitempty"`
	Rules   []string `yaml:"rules" json:"rules"`
}

// Lines are sample lines: ones that sound like the persona, and ones that
// don't. For tone only.
type Lines struct {
	Good []string `yaml:"good" json:"good,omitempty"`
	Bad  []string `yaml:"bad" json:"bad,omitempty"`
	// Greetings are spoken word for word when a call connects and the
	// operator hasn't said anything yet: one at random, from the voice-line
	// store once it has been made. A persona's own replace the base's.
	Greetings []string `yaml:"greetings" json:"greetings,omitempty"`
}

// Operator is the one person the Front talks to.
type Operator struct {
	ID string `yaml:"id" json:"id"`
	// Name is the operator's name.
	Name string `yaml:"name" json:"name"`
	// CallAs is how the persona addresses them ("Sam", "boss"); defaults
	// to Name.
	CallAs string `yaml:"call_as" json:"call_as,omitempty"`
	// Pronouns, if given, are used when the persona speaks of them.
	Pronouns string `yaml:"pronouns" json:"pronouns,omitempty"`
	// Languages they speak, the default first; defaults to English. The
	// persona mirrors a switch between them.
	Languages []string `yaml:"languages" json:"languages,omitempty"`
	// About lists facts the persona simply knows about them.
	About []string `yaml:"about" json:"about,omitempty"`
	// Prefs lists how they like to be talked to.
	Prefs []string `yaml:"prefs" json:"prefs,omitempty"`
	// Persona is the id of the persona the assistant uses with them.
	Persona string `yaml:"persona" json:"persona"`
	// Zone is their time zone, an IANA name such as Europe/Vilnius; UTC
	// when empty. Times shown to the Front and the brain are in it.
	Zone string `yaml:"zone" json:"zone,omitempty"`
	// Telegram is their Telegram account: a user id, @username or +phone
	// (docs/gateways.md). The persona answers and calls only operators.
	Telegram string `yaml:"telegram,omitempty" json:"telegram,omitempty"`
	// Pulse reads the operator's Pulse: its events and states feed the
	// computed status and the brain's subscriptions and watches.
	Pulse *PulseFeed `yaml:"pulse,omitempty" json:"pulse,omitempty"`
}

// PulseFeed is where an operator's Pulse is followed: over NATS, with a
// Pulse client of their own.
type PulseFeed struct {
	// URL is Pulse's NATS address: tls://pulse.example.com:4222.
	URL string `yaml:"url" json:"url"`
	// Creds is the Pulse client's credentials (its .creds file), as a
	// secret reference: ${PULSE_CREDS}.
	Creds string `yaml:"creds" json:"creds"`
	// API is pulsed's HTTPS address, which serves the keys that sign state
	// changes: https://pulse.example.com.
	API string `yaml:"api" json:"api"`
	// Subject is the events to follow, a pattern the client's subscribe
	// grants cover; "evt.>" when empty. State changes are read from it too.
	Subject string `yaml:"subject,omitempty" json:"subject,omitempty"`
	// Publish publishes what happens on wisp for the operator under
	// evt.wisp.> (conversations, sessions, workers, notes, calls):
	// metadata only, never what was said. The client needs publish grants
	// on evt.wisp.>.
	Publish bool `yaml:"publish,omitempty" json:"publish,omitempty"`
}

// Location returns the operator's time zone.
func (o Operator) Location() (*time.Location, error) {
	if o.Zone == "" {
		return time.UTC, nil
	}
	if o.Zone == "Local" {
		return nil, errors.New("operator: zone must be an IANA name, not Local")
	}
	loc, err := time.LoadLocation(o.Zone)
	if err != nil {
		return nil, fmt.Errorf("operator: zone: %w", err)
	}
	return loc, nil
}

// Base returns the project's base personality.
func Base() Persona {
	p, err := Parse(baseYAML)
	if err != nil {
		panic(fmt.Sprintf("persona: built-in base: %v", err)) // covered by tests
	}
	return p
}

// Parse reads a persona (or a base personality) from YAML. Unknown fields
// are errors, so a typo doesn't silently drop a rule.
func Parse(b []byte) (Persona, error) {
	var p Persona
	if err := decode(b, &p); err != nil {
		return p, fmt.Errorf("persona: %w", err)
	}
	return p, nil
}

// LoadBundle reads the persona of a bundle directory.
func LoadBundle(dir string) (Persona, error) {
	b, err := os.ReadFile(filepath.Join(dir, BundleFile))
	if err != nil {
		return Persona{}, fmt.Errorf("persona: bundle: %w", err)
	}
	p, err := Parse(b)
	if err != nil {
		return p, fmt.Errorf("%w (in %s)", err, dir)
	}
	return p, nil
}

func decode(b []byte, v any) error {
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	return dec.Decode(v)
}

// Merge lays persona p over base. Identity, lines and quirks come from p;
// traits, quirks and moods override the base by name; behaviour sections
// add rules (or replace them, unless locked); never items only add; the
// values are the base's alone.
func Merge(base, p Persona) (Persona, error) {
	var errs []error
	if len(p.Values) > 0 {
		errs = append(errs, errors.New("persona: values are shared by every persona; set them in the base personality"))
	}
	out := p
	out.Values = slices.Clone(base.Values)
	out.Traits = mergeByName(base.Traits, p.Traits, func(t Trait) string { return t.Name })
	out.Moods = mergeByName(base.Moods, p.Moods, func(m Mood) string { return m.Name })
	out.Quirks = slices.DeleteFunc(mergeByName(base.Quirks, p.Quirks, func(q Quirk) string { return q.Name }),
		func(q Quirk) bool { return q.Off })

	out.Behaviour = slices.Clone(base.Behaviour)
	for _, s := range p.Behaviour {
		i := slices.IndexFunc(out.Behaviour, func(b Section) bool { return strings.EqualFold(b.Name, s.Name) })
		switch {
		case i < 0:
			out.Behaviour = append(out.Behaviour, Section{Name: s.Name, Rules: s.Rules})
		case s.Replace && out.Behaviour[i].Locked:
			errs = append(errs, fmt.Errorf("persona: behaviour %q is locked: add rules to it, don't replace it", s.Name))
		case s.Replace:
			out.Behaviour[i].Rules = slices.Clone(s.Rules)
		default:
			b := out.Behaviour[i]
			b.Rules = append(slices.Clone(b.Rules), s.Rules...)
			out.Behaviour[i] = b
		}
	}
	out.Never = dedupe(append(slices.Clone(base.Never), p.Never...))
	out.Lines.Bad = dedupe(append(slices.Clone(base.Lines.Bad), p.Lines.Bad...))
	out.Lines.Good = dedupe(append(slices.Clone(base.Lines.Good), p.Lines.Good...))
	out.Lines.Greetings = dedupe(slices.Clone(base.Lines.Greetings))
	if len(p.Lines.Greetings) > 0 {
		out.Lines.Greetings = dedupe(slices.Clone(p.Lines.Greetings))
	}
	if err := errors.Join(errs...); err != nil {
		return out, err
	}
	return out, out.Validate()
}

func mergeByName[T any](base, over []T, name func(T) string) []T {
	out := slices.Clone(base)
	for _, o := range over {
		i := slices.IndexFunc(out, func(b T) bool { return strings.EqualFold(name(b), name(o)) })
		if i < 0 {
			out = append(out, o)
		} else {
			out[i] = o
		}
	}
	return out
}

func dedupe(s []string) []string {
	var out []string
	for _, v := range s {
		if !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out
}

// Validate reports missing or malformed fields.
func (p Persona) Validate() error {
	var errs []error
	need := func(field, v string) {
		if strings.TrimSpace(v) == "" {
			errs = append(errs, fmt.Errorf("persona %s: %s is required", p.ID, field))
		}
	}
	need("id", p.ID)
	need("name", p.Name)
	need("summary", p.Summary)
	for _, t := range p.Traits {
		if t.Name == "" || t.Level == "" || t.Practice == "" {
			errs = append(errs, fmt.Errorf("persona %s: trait %q needs name, level and practice", p.ID, t.Name))
		}
	}
	for _, q := range p.Quirks {
		if q.Name == "" || q.Often == "" {
			errs = append(errs, fmt.Errorf("persona %s: quirk %q needs name and often", p.ID, q.Name))
		}
		if q.MaxRate < 0 || q.MaxRate > 1 {
			errs = append(errs, fmt.Errorf("persona %s: quirk %q: max_rate %v is not in 0..1", p.ID, q.Name, q.MaxRate))
		}
		if q.MaxRate > 0 && q.Pattern == "" {
			errs = append(errs, fmt.Errorf("persona %s: quirk %q: max_rate needs a pattern to measure it", p.ID, q.Name))
		}
		if _, err := regexp.Compile(q.Pattern); err != nil {
			errs = append(errs, fmt.Errorf("persona %s: quirk %q: %w", p.ID, q.Name, err))
		}
	}
	for _, m := range p.Moods {
		need("mood name", m.Name)
		need("mood "+m.Name+" text", m.Text)
	}
	for _, s := range p.Behaviour {
		need("behaviour name", s.Name)
		if len(s.Rules) == 0 {
			errs = append(errs, fmt.Errorf("persona %s: behaviour %q has no rules", p.ID, s.Name))
		}
	}
	return errors.Join(errs...)
}

// WithDefaults returns o with CallAs and Languages filled in.
func (o Operator) WithDefaults() Operator {
	if o.CallAs == "" {
		o.CallAs = o.Name
	}
	if len(o.Languages) == 0 {
		o.Languages = []string{"English"}
	}
	return o
}

// Validate reports missing fields.
func (o Operator) Validate() error {
	var errs []error
	if strings.TrimSpace(o.ID) == "" {
		errs = append(errs, errors.New("operator: id is required"))
	}
	if strings.TrimSpace(o.Name) == "" {
		errs = append(errs, errors.New("operator: name is required"))
	}
	if _, err := o.Location(); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}
