// Package setup is the Front's and the brain's configuration as data:
// sources, status, phrase lists, settings, the operator's MCP
// servers, the base personality, the personas and the operators. A setup YAML file seeds an empty database once; after that
// the database is the source of truth ("Setup" in docs/front.md).
package setup

import (
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/brain"
	"github.com/aurimasniekis/go-wisp/internal/conversation"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/memory"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/signin"
	"github.com/aurimasniekis/go-wisp/internal/status"
	"github.com/aurimasniekis/go-wisp/internal/telegram"
	"github.com/aurimasniekis/go-wisp/internal/tools"
	"github.com/aurimasniekis/go-wisp/internal/voice"
	defaultpersona "github.com/aurimasniekis/go-wisp/personas/default"
)

//go:embed default.yaml
var defaultYAML []byte

// DefaultPersona is the id of the built-in persona.
const DefaultPersona = "default"

// File is the setup YAML format. Every section it has replaces the built-in
// section as a whole; the sections it leaves out keep the built-in ones.
// Paths are relative to the file.
type File struct {
	Front *front.Settings `yaml:"front"`
	Brain *brain.Settings `yaml:"brain"`
	// MCP is the operator's MCP servers, by name.
	MCP tools.Set `yaml:"mcp"`
	// Conversations sets when conversations end.
	Conversations *conversation.Settings `yaml:"conversations"`
	// Memory sets what the assistant remembers (docs/memory.md).
	Memory *memory.Settings `yaml:"memory"`
	// Topics sets when a talk in the iOS app ends (docs/ios-app.md).
	Topics *applog.TopicSettings `yaml:"topics"`
	// Voice sets text to speech and speech to text (docs/voice.md).
	Voice *voice.Settings `yaml:"voice"`
	// Telegram is the Telegram gateway (docs/gateways.md).
	Telegram *telegram.Settings `yaml:"telegram"`
	// SSOProviders are the console's OpenID Connect providers, and SignIn
	// the sign-in settings (docs/console.md, "Accounts and sign-in").
	SSOProviders []signin.SSOProvider `yaml:"sso_providers"`
	SignIn       *signin.Settings     `yaml:"sign_in"`
	Operator     *persona.Operator    `yaml:"operator"`
	// Personas are bundles to load, besides the built-in default.
	Personas []PersonaRef `yaml:"personas"`
	// Base is a base personality file; empty keeps the built-in one.
	Base string `yaml:"base"`
	// Prompt is a prompt template file; empty keeps the built-in one.
	Prompt  string              `yaml:"prompt"`
	Sources []front.Source      `yaml:"sources"`
	Status  []front.StatusField `yaml:"status"`
	// Abilities is an older setup's section, read and ignored: the Front
	// hands the brain anything that needs doing.
	Abilities any            `yaml:"abilities,omitempty"`
	Unsayable []front.Phrase `yaml:"unsayable"`
	Register  []front.Phrase `yaml:"register"`
}

// PersonaRef points to a persona bundle directory.
type PersonaRef struct {
	Path string `yaml:"path"`
}

// Data is a complete, resolved setup.
type Data struct {
	Catalog front.Catalog
	Brain   brain.Settings
	MCP     tools.Set
	// Conversations sets when conversations end.
	Conversations conversation.Settings
	// Memory sets what the assistant remembers.
	Memory memory.Settings
	// Topics sets when a talk in the iOS app ends.
	Topics       applog.TopicSettings
	Voice        voice.Settings
	Telegram     telegram.Settings
	SSOProviders []signin.SSOProvider
	SignIn       signin.Settings
	// BrainPrompt is the brain's instructions; empty means the built-in ones.
	BrainPrompt string
	// Prompts names the stored prompt versions the setup holds ("front@3"),
	// by prompt id; empty for a setup read from a file.
	Prompts map[string]string
	Base    persona.Persona
	// Personas are unmerged; the built-in default is always among them.
	Personas  []persona.Persona
	Operators []persona.Operator
}

// Default returns the built-in setup. It has no operator.
func Default() Data {
	var f File
	if err := decode(defaultYAML, &f); err != nil {
		panic(fmt.Sprintf("setup: built-in default: %v", err)) // covered by tests
	}
	p, err := persona.Parse(defaultpersona.YAML)
	if err != nil {
		panic(fmt.Sprintf("setup: built-in persona: %v", err)) // covered by tests
	}
	return Data{
		Catalog: front.Catalog{Settings: *f.Front, Sources: f.Sources, Status: f.Status,
			Unsayable: f.Unsayable, Register: f.Register},
		Brain:    *f.Brain,
		MCP:      f.MCP,
		Base:     persona.Base(),
		Personas: []persona.Persona{p},
	}
}

// ReadFile reads a setup file, lays it over the built-in setup and checks
// the result.
func ReadFile(path string) (Data, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return Data{}, fmt.Errorf("setup: %w", err)
	}
	var f File
	if err := decode(b, &f); err != nil {
		return Data{}, fmt.Errorf("setup: %s: %w", path, err)
	}
	d, err := f.over(Default(), filepath.Dir(path))
	if err != nil {
		return d, fmt.Errorf("setup: %s: %w", path, err)
	}
	return d, d.Validate()
}

// over lays f over d, reading the files f names relative to dir.
func (f File) over(d Data, dir string) (Data, error) {
	rel := func(p string) string {
		if filepath.IsAbs(p) {
			return p
		}
		return filepath.Join(dir, p)
	}
	c := &d.Catalog
	if f.Front != nil {
		c.Settings = *f.Front
	}
	if f.Brain != nil {
		d.Brain = *f.Brain
	}
	if f.Conversations != nil {
		d.Conversations = *f.Conversations
	}
	if f.Memory != nil {
		d.Memory = *f.Memory
	}
	if f.Topics != nil {
		d.Topics = *f.Topics
	}
	if f.Voice != nil {
		d.Voice = *f.Voice
	}
	if f.Telegram != nil {
		d.Telegram = *f.Telegram
	}
	if f.SSOProviders != nil {
		d.SSOProviders = f.SSOProviders
	}
	if f.SignIn != nil {
		d.SignIn = *f.SignIn
	}
	if f.MCP != nil {
		d.MCP = f.MCP
	}
	if f.Sources != nil {
		c.Sources = f.Sources
	}
	if f.Status != nil {
		c.Status = f.Status
	}
	if f.Unsayable != nil {
		c.Unsayable = f.Unsayable
	}
	if f.Register != nil {
		c.Register = f.Register
	}
	if f.Prompt != "" {
		b, err := os.ReadFile(rel(f.Prompt))
		if err != nil {
			return d, fmt.Errorf("prompt: %w", err)
		}
		c.Prompt = string(b)
	}
	if f.Base != "" {
		b, err := os.ReadFile(rel(f.Base))
		if err != nil {
			return d, fmt.Errorf("base: %w", err)
		}
		if d.Base, err = persona.Parse(b); err != nil {
			return d, fmt.Errorf("base: %w", err)
		}
	}
	for _, ref := range f.Personas {
		p, err := persona.LoadBundle(rel(ref.Path))
		if err != nil {
			return d, err
		}
		d.Personas = append(d.Personas, p)
	}
	if f.Operator != nil {
		d.Operators = []persona.Operator{*f.Operator}
	}
	return d, d.settleMCP()
}

// settleMCP moves a setup file's brain.mcp onto the servers (for: brain)
// and works the brain's list out from them.
func (d *Data) settleMCP() error {
	if err := d.MCP.Check("the setup file's brain.mcp", d.Brain.MCP); err != nil {
		return err
	}
	d.MCP = d.MCP.Allow(tools.ForBrain, d.Brain.MCP)
	d.Brain.MCP = d.MCP.For(tools.ForBrain)
	return nil
}

func decode(b []byte, v any) error {
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	return dec.Decode(v)
}

// secretRef is a whole ${NAME} reference.
var secretRef = regexp.MustCompile(`^\$\{[A-Za-z_][A-Za-z0-9_]*\}$`)

// Validate reports every inconsistency in d.
func (d *Data) Validate() error {
	errs := []error{d.Catalog.Validate(), d.Brain.Validate(), d.MCP.Validate(), d.MCP.Check("the brain settings (mcp)", d.Brain.MCP),
		d.Conversations.Validate(), d.Memory.Validate(), d.Topics.Validate(), d.Voice.Validate(), d.Telegram.Validate(), signin.ValidateSSO(d.SSOProviders, d.SignIn), status.Compile(d.Catalog.Status)}
	for src := range d.Conversations.Sources {
		if _, ok := d.Catalog.Source(src); !ok {
			errs = append(errs, fmt.Errorf("setup: conversations: unknown source %q", src))
		}
	}
	if err := d.Base.Validate(); err != nil {
		errs = append(errs, fmt.Errorf("setup: base: %w", err))
	}
	ids := map[string]bool{}
	for _, p := range d.Personas {
		if p.ID == BasePersona {
			errs = append(errs, fmt.Errorf("setup: persona id %q is reserved for the base personality", p.ID))
		}
		if ids[p.ID] {
			errs = append(errs, fmt.Errorf("setup: persona %q is listed twice", p.ID))
		}
		ids[p.ID] = true
		if _, err := persona.Merge(d.Base, p); err != nil {
			errs = append(errs, fmt.Errorf("setup: %w", err))
		}
	}
	if len(d.Operators) == 0 {
		errs = append(errs, errors.New("setup: there is no operator"))
	}
	ops := map[string]bool{}
	for i := range d.Operators {
		o := &d.Operators[i]
		if o.Persona == "" {
			o.Persona = DefaultPersona
		}
		if p := o.Pulse; p != nil {
			if !strings.HasPrefix(p.URL, "tls://") && !strings.HasPrefix(p.URL, "nats://") {
				errs = append(errs, fmt.Errorf("setup: operator %s: pulse.url %q: Pulse's NATS address, tls://host:4222", o.ID, p.URL))
			}
			if !secretRef.MatchString(p.Creds) {
				errs = append(errs, fmt.Errorf("setup: operator %s: pulse.creds must be a secret reference, ${NAME}", o.ID))
			}
			if !strings.HasPrefix(p.API, "https://") && !strings.HasPrefix(p.API, "http://") {
				errs = append(errs, fmt.Errorf("setup: operator %s: pulse.api %q: pulsed's address, https://host", o.ID, p.API))
			}
		}
		if o.Telegram != "" {
			if _, err := telegram.ParsePeer(o.Telegram); err != nil {
				errs = append(errs, fmt.Errorf("setup: operator %s: telegram: %w", o.ID, err))
			}
		}
		if err := o.Validate(); err != nil {
			errs = append(errs, fmt.Errorf("setup: %w", err))
		}
		if ops[o.ID] {
			errs = append(errs, fmt.Errorf("setup: operator %q is listed twice", o.ID))
		}
		ops[o.ID] = true
		if !ids[o.Persona] {
			errs = append(errs, fmt.Errorf("setup: operator %q uses unknown persona %q", o.ID, o.Persona))
		}
	}
	return errors.Join(errs...)
}

// For returns what a Front for an operator needs: the catalog, the merged
// persona and the operator. An empty id means the first operator.
func (d Data) For(operatorID string) (front.Catalog, persona.Persona, persona.Operator, error) {
	for _, o := range d.Operators {
		if operatorID != "" && o.ID != operatorID {
			continue
		}
		if o.Persona == "" {
			o.Persona = DefaultPersona
		}
		for _, p := range d.Personas {
			if p.ID == o.Persona {
				m, err := persona.Merge(d.Base, p)
				return d.Catalog, m, o, err
			}
		}
		return d.Catalog, persona.Persona{}, o, fmt.Errorf("setup: operator %q uses unknown persona %q", o.ID, o.Persona)
	}
	return d.Catalog, persona.Persona{}, persona.Operator{}, fmt.Errorf("setup: no operator %q", operatorID)
}
