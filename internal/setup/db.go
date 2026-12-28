package setup

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/aurimasniekis/go-x/apperr"

	"github.com/aurimasniekis/go-wisp/internal/brain"
	"github.com/aurimasniekis/go-wisp/internal/config"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/prompts"
	"github.com/aurimasniekis/go-wisp/internal/signin"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/tools"
)

// ErrNotSeeded reports a database without a setup.
var ErrNotSeeded = errors.New("setup: the database has no setup yet; run wisp seed")

// Resource kinds ("Configuration as resources" in docs/console.md).
const (
	KindOperator    = "operator"
	KindPersona     = "persona"
	KindSource      = "source"
	KindStatusField = "status_field"
	KindPhraseList  = "phrase_list"
	KindMCPServer   = "mcp_server"
	KindRoutine     = "routine"
	KindSSOProvider = "sso_provider"
	KindSettings    = "settings"
)

// Kinds lists every resource kind of the setup.
var Kinds = []string{KindOperator, KindPersona, KindSource, KindStatusField, KindPhraseList, KindMCPServer, KindRoutine, KindSSOProvider, KindSettings}

// Ids of fixed resources.
const (
	BasePersona      = "base" // the persona resource holding the base personality
	SettingsFront    = "front"
	SettingsBrain    = "brain"
	SettingsConvs    = "conversations"
	SettingsMemory   = "memory"
	SettingsTopics   = "topics"
	SettingsVoice    = "voice"
	SettingsTelegram = "telegram"
	SettingsSignIn   = "sign_in"
	PhrasesUnsayable = "unsayable"
	PhrasesRegister  = "register"
)

// PhraseList is the document of a phrase_list resource.
type PhraseList struct {
	Phrases []front.Phrase `json:"phrases"`
}

// Seeded says when and from what the stored setup came.
type Seeded struct {
	At   time.Time `json:"at"`
	From string    `json:"from"`
	// Hash identifies the setup's content.
	Hash string `json:"hash"`
}

// Checker returns the config.Store check: every write must leave a setup
// that loads and validates.
func Checker() func(ctx context.Context, q config.Querier) error {
	return func(ctx context.Context, q config.Querier) error {
		d, err := FromResources(ctx, q)
		if err != nil {
			return apperr.New(apperr.CodeInvalid, "%s", err.Error())
		}
		if err := d.Validate(); err != nil {
			return apperr.New(apperr.CodeInvalid, "%s", err.Error())
		}
		return nil
	}
}

func doc(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(fmt.Sprintf("setup: encode %T: %v", v, err)) // plain data; covered by tests
	}
	return b
}

// Writes returns d as resource writes.
func Writes(d Data) []config.Write {
	// A brain list set in code goes onto its servers, where it is stored.
	d.MCP = d.MCP.Allow(tools.ForBrain, d.Brain.MCP)
	var ws []config.Write
	add := func(kind, id string, pos int, v any) {
		ws = append(ws, config.Write{Kind: kind, ID: id, Position: pos, Doc: doc(v)})
	}
	for i, o := range d.Operators {
		add(KindOperator, o.ID, i, o)
	}
	add(KindPersona, BasePersona, 0, d.Base)
	for i, p := range d.Personas {
		add(KindPersona, p.ID, i+1, p)
	}
	c := d.Catalog
	for i, s := range c.Sources {
		add(KindSource, s.ID, i, s)
	}
	for i, f := range c.Status {
		add(KindStatusField, f.Name, i, f)
	}
	add(KindPhraseList, PhrasesUnsayable, 0, PhraseList{Phrases: nonNil(c.Unsayable)})
	add(KindPhraseList, PhrasesRegister, 1, PhraseList{Phrases: nonNil(c.Register)})
	for i, name := range d.MCP.Names() {
		add(KindMCPServer, name, i, d.MCP[name])
	}
	b := d.Brain
	for i, r := range b.Routines {
		add(KindRoutine, r.ID, i, r)
	}
	b.Routines = nil
	add(KindSettings, SettingsFront, 0, c.Settings)
	add(KindSettings, SettingsBrain, 1, b)
	add(KindSettings, SettingsConvs, 2, d.Conversations)
	add(KindSettings, SettingsVoice, 3, d.Voice)
	add(KindSettings, SettingsTelegram, 4, d.Telegram)
	add(KindSettings, SettingsSignIn, 5, d.SignIn)
	add(KindSettings, SettingsMemory, 6, d.Memory)
	add(KindSettings, SettingsTopics, 7, d.Topics)
	for i, p := range d.SSOProviders {
		add(KindSSOProvider, p.ID, i, p)
	}
	return ws
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// FromResources reads the setup from the resources and the prompts, through q
// (a transaction or the reader pool). It does not validate.
func FromResources(ctx context.Context, q config.Querier) (Data, error) {
	var d Data
	read := func(kind string, fn func(r config.Resource) error) error {
		rs, err := config.List(ctx, q, kind)
		if err != nil {
			return err
		}
		for _, r := range rs {
			if err := fn(r); err != nil {
				return fmt.Errorf("setup: %s %q: %w", kind, r.ID, err)
			}
		}
		return nil
	}
	c := &d.Catalog
	d.MCP = tools.Set{}
	err := errors.Join(
		read(KindOperator, func(r config.Resource) error {
			var o persona.Operator
			err := json.Unmarshal(r.Doc, &o)
			d.Operators = append(d.Operators, o)
			return errors.Join(err, sameID(o.ID, r.ID))
		}),
		read(KindPersona, func(r config.Resource) error {
			var p persona.Persona
			if err := json.Unmarshal(r.Doc, &p); err != nil {
				return err
			}
			if err := sameID(p.ID, r.ID); err != nil {
				return err
			}
			if r.ID == BasePersona {
				d.Base = p
			} else {
				d.Personas = append(d.Personas, p)
			}
			return nil
		}),
		read(KindSource, func(r config.Resource) error {
			var s front.Source
			err := json.Unmarshal(r.Doc, &s)
			c.Sources = append(c.Sources, s)
			return errors.Join(err, sameID(s.ID, r.ID))
		}),
		read(KindStatusField, func(r config.Resource) error {
			var f front.StatusField
			err := json.Unmarshal(r.Doc, &f)
			c.Status = append(c.Status, f)
			return errors.Join(err, sameID(f.Name, r.ID))
		}),
		read(KindPhraseList, func(r config.Resource) error {
			var l PhraseList
			if err := json.Unmarshal(r.Doc, &l); err != nil {
				return err
			}
			switch r.ID {
			case PhrasesUnsayable:
				c.Unsayable = l.Phrases
			case PhrasesRegister:
				c.Register = l.Phrases
			default:
				return errors.New("unknown phrase list")
			}
			return nil
		}),
		read(KindMCPServer, func(r config.Resource) error {
			var s tools.Server
			err := json.Unmarshal(r.Doc, &s)
			d.MCP[r.ID] = s
			return err
		}),
		read(KindSSOProvider, func(r config.Resource) error {
			var p signin.SSOProvider
			err := json.Unmarshal(r.Doc, &p)
			d.SSOProviders = append(d.SSOProviders, p)
			return errors.Join(err, sameID(p.ID, r.ID))
		}),
		read(KindSettings, func(r config.Resource) error {
			switch r.ID {
			case SettingsFront:
				return json.Unmarshal(r.Doc, &c.Settings)
			case SettingsBrain:
				return json.Unmarshal(r.Doc, &d.Brain)
			case SettingsConvs:
				return json.Unmarshal(r.Doc, &d.Conversations)
			case SettingsMemory:
				return json.Unmarshal(r.Doc, &d.Memory)
			case SettingsTopics:
				return json.Unmarshal(r.Doc, &d.Topics)
			case SettingsVoice:
				return json.Unmarshal(r.Doc, &d.Voice)
			case SettingsTelegram:
				return json.Unmarshal(r.Doc, &d.Telegram)
			case SettingsSignIn:
				return json.Unmarshal(r.Doc, &d.SignIn)
			default:
				return errors.New("unknown settings document")
			}
		}),
	)
	if err != nil {
		return d, err
	}
	// Routines after the brain settings, which would otherwise replace them.
	if err := read(KindRoutine, func(r config.Resource) error {
		var rt brain.Routine
		err := json.Unmarshal(r.Doc, &rt)
		d.Brain.Routines = append(d.Brain.Routines, rt)
		return errors.Join(err, sameID(rt.ID, r.ID))
	}); err != nil {
		return d, err
	}
	d.Brain.MCP = d.MCP.For(tools.ForBrain)
	d.Prompts = map[string]string{}
	for _, id := range []string{prompts.Front, prompts.Brain} {
		v, err := prompts.Latest(ctx, q, id)
		if errors.Is(err, apperr.ErrNotFound) {
			continue
		}
		if err != nil {
			return d, fmt.Errorf("setup: prompt %s: %w", id, err)
		}
		d.Prompts[id] = v.Ref()
		switch id {
		case prompts.Front:
			c.Prompt, c.PromptRef = v.Body, v.Ref()
		case prompts.Brain:
			d.BrainPrompt = v.Body
		}
	}
	return d, nil
}

// sameID checks that a document names the resource it is stored as.
func sameID(doc, id string) error {
	if doc != id {
		return fmt.Errorf("the document's id (or name) is %q, not the resource's id", doc)
	}
	return nil
}

// Stores are what Save and Load work with.
type Stores struct {
	DB      *store.DB
	Config  *config.Store
	Prompts *prompts.Store
}

// NewStores returns Stores without a change feed (the CLI's).
func NewStores(db *store.DB) Stores {
	return Stores{DB: db, Config: config.New(db, nil, Checker()), Prompts: prompts.New(db, nil)}
}

// Seed stores d only when the database has no setup yet, and reports
// whether it did.
func Seed(ctx context.Context, st Stores, d Data, from string) (bool, error) {
	if _, err := Info(ctx, st.DB); err == nil {
		return false, nil
	} else if !errors.Is(err, ErrNotSeeded) {
		return false, err
	}
	return true, Save(ctx, st, d, from)
}

// FillSettings writes the settings documents a database seeded before they
// existed lacks, with their defaults; the others are left as they are.
func FillSettings(ctx context.Context, st Stores) error {
	for _, w := range Writes(Data{}) {
		if w.Kind != KindSettings {
			continue
		}
		_, err := st.Config.Get(ctx, w.Kind, w.ID)
		if err == nil {
			continue
		}
		if !errors.Is(err, apperr.ErrNotFound) {
			return err
		}
		w.Create = true
		if _, err := st.Config.Apply(ctx, "setup", w); err != nil && !errors.Is(err, apperr.ErrAlreadyExists) {
			return fmt.Errorf("setup: fill settings %s: %w", w.ID, err)
		}
	}
	return nil
}

// Save replaces the stored setup with d: every resource, and a new version
// of each prompt whose text differs from its latest one. Items,
// conversations and feedback are kept.
func Save(ctx context.Context, st Stores, d Data, from string) error {
	if err := d.Validate(); err != nil {
		return err
	}
	const by = "setup"
	if err := savePrompts(ctx, st.Prompts, by, d); err != nil {
		return err
	}
	if err := st.Config.Replace(ctx, by, Kinds, Writes(d), markAppSources(ctx)); err != nil {
		return err
	}
	whole, err := json.Marshal(d)
	if err != nil {
		return fmt.Errorf("setup: %w", err)
	}
	sum := sha256.Sum256(whole)
	b, err := json.Marshal(Seeded{At: time.Now(), From: from, Hash: hex.EncodeToString(sum[:])})
	if err != nil {
		return err
	}
	return st.DB.Tx(ctx, "setup.seeded", func(tx *store.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO meta (key, value, updated_at) VALUES ('seeded', ?, ?)
			ON CONFLICT (key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`, string(b), tx.Now().UnixMicro())
		return err
	})
}

func savePrompts(ctx context.Context, ps *prompts.Store, by string, d Data) error {
	for _, p := range []struct{ id, name, desc, body string }{
		{prompts.Front, "Front", "The Front's prompt template (docs/front.md).", or(d.Catalog.Prompt, front.DefaultPrompt)},
		{prompts.Brain, "Brain", "The brain sessions' instructions (docs/brain.md).", or(d.BrainPrompt, brain.Prompt)},
	} {
		_, err := ps.Get(ctx, p.id)
		switch {
		case errors.Is(err, apperr.ErrNotFound):
			_, err = ps.Create(ctx, by, p.id, p.name, p.desc, p.body)
		case err == nil:
			_, err = ps.PublishBody(ctx, by, p.id, p.body, "from the setup")
		}
		if err != nil {
			return fmt.Errorf("setup: prompt %s: %w", p.id, err)
		}
	}
	return nil
}

func or(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// Info returns where the stored setup came from, or ErrNotSeeded.
func Info(ctx context.Context, db *store.DB) (Seeded, error) {
	var s Seeded
	var v string
	err := db.Read().QueryRowContext(ctx, `SELECT value FROM meta WHERE key = 'seeded'`).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return s, ErrNotSeeded
	}
	if err != nil {
		return s, err
	}
	return s, json.Unmarshal([]byte(v), &s)
}

// Load reads and validates the stored setup.
func Load(ctx context.Context, db *store.DB) (Data, error) {
	if _, err := Info(ctx, db); err != nil {
		return Data{}, err
	}
	d, err := FromResources(ctx, db.Read())
	if err != nil {
		return d, err
	}
	return d, d.Validate()
}

// UpgradeBuiltins brings stored built-in prompts that nobody edited up to
// this binary's: a prompt whose latest published text is an earlier
// built-in (front.PastPrompts, brain.PastPrompts) and that has no draft gets
// the current built-in published as its next version. Edited and custom
// prompts are left alone. It returns the prompts it updated.
func UpgradeBuiltins(ctx context.Context, ps *prompts.Store, by string) ([]string, error) {
	var done []string
	for _, b := range []struct {
		id, body string
		past     []string
	}{
		{prompts.Front, front.DefaultPrompt, front.PastPrompts},
		{prompts.Brain, brain.Prompt, brain.PastPrompts},
	} {
		p, err := ps.Get(ctx, b.id)
		if errors.Is(err, apperr.ErrNotFound) {
			continue
		}
		if err != nil {
			return done, fmt.Errorf("setup: prompt %s: %w", b.id, err)
		}
		if p.Draft != nil || p.Latest == nil || !slices.Contains(b.past, p.Latest.SHA256) {
			continue
		}
		ok, err := ps.PublishBody(ctx, by, b.id, b.body, "the built-in prompt, updated with wisp")
		if err != nil {
			return done, fmt.Errorf("setup: prompt %s: %w", b.id, err)
		}
		if ok {
			done = append(done, b.id)
		}
	}
	return done, nil
}
