// Command formgen writes the console's configuration forms (docs/console.md,
// "Configuration as resources"): one form per kind and settings document,
// derived from the Go types the setup decodes and their doc comments, so a
// form always matches what is checked. Overrides below add what the types
// can't say: fixed values, references to other kinds, secrets, long text.
//
// Usage: go run ./internal/setup/formgen <out.json>
package main

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"os"
	"reflect"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/aurimasniekis/go-x/claude/settings"

	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/brain"
	"github.com/aurimasniekis/go-wisp/internal/conversation"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/memory"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/signin"
	"github.com/aurimasniekis/go-wisp/internal/telegram"
	"github.com/aurimasniekis/go-wisp/internal/tools"
	"github.com/aurimasniekis/go-wisp/internal/voice"
)

// Field is one input of a form, or a group of them.
type Field struct {
	Key   string `json:"key,omitempty"`
	Label string `json:"label"`
	Doc   string `json:"doc,omitempty"`
	// Type is string, text (several lines), int, number, bool, duration
	// (nanoseconds in the document, "90s" in the form), object, list, map,
	// or json (edited as JSON).
	Type string `json:"type"`
	// Optional fields are left out of the document when empty.
	Optional bool     `json:"optional,omitempty"`
	Enum     []string `json:"enum,omitempty"`
	// Labels name enum values for people ("Workers (Claude Code)").
	Labels map[string]string `json:"labels,omitempty"`
	// Suggest are usual values; others are allowed.
	Suggest []string `json:"suggest,omitempty"`
	// Ref is a kind (or "secret") whose ids the input offers.
	Ref string `json:"ref,omitempty"`
	// Secret marks a value that must be a ${NAME} secret reference.
	Secret bool    `json:"secret,omitempty"`
	Fields []Field `json:"fields,omitempty"`
	// Item is a list's or a map's value.
	Item *Field `json:"item,omitempty"`
	// Keys are a map's usual keys, offered first.
	Keys []string `json:"keys,omitempty"`
}

type override struct {
	typ    string
	enum   []string
	sug    []string
	ref    string
	secret bool
	label  string
	keys   []string
}

// overrides by "<Go type>.<json key>", or "<Go type>.<json key>[]" for a list's
// or map's values.
var overrides = map[string]override{
	"front.Settings.routing":           {enum: []string{front.Declared, front.Implied}},
	"front.Checks.style":               {enum: []string{front.CheckOff, front.CheckReport, front.CheckRetry}},
	"front.Checks.leaks":               {enum: []string{front.CheckOff, front.CheckReport, front.CheckRetry}},
	"applog.TopicSettings.model":       {sug: []string{"haiku", "sonnet"}},
	"front.Settings.quiet_to":          {ref: setup.KindSource},
	"front.Settings.call_via":          {ref: setup.KindSource},
	"front.Settings.model":             {sug: []string{"haiku", "sonnet", "opus"}},
	"front.NoteRoute.to":               {ref: setup.KindSource},
	"front.Source.in":                  {enum: []string{front.Text, front.Speech}},
	"front.Source.out":                 {enum: []string{front.Text, front.Speech}},
	"front.Source.companion":           {ref: setup.KindSource},
	"front.Source.summary":             {typ: "text"},
	"front.Rules.notes":                {typ: "text"},
	"front.StatusField.doc":            {typ: "text"},
	"front.StatusField.expr":           {typ: "text"},
	"front.StatusValue.hint":           {typ: "text"},
	"front.StatusValue.avoid[]":        {ref: setup.KindSource},
	"brain.Settings.model":             {sug: []string{"haiku", "sonnet", "opus"}},
	"persona.PulseFeed.subject":        {sug: []string{"evt.>"}},
	"brain.Settings.ask_wait":          {keys: []string{"low", "normal", "high"}},
	"brain.Routine.description":        {typ: "text"},
	"brain.Routine.cond":               {typ: "text"},
	"persona.Operator.persona":         {ref: setup.KindPersona},
	"persona.Operator.about[]":         {typ: "text"},
	"persona.Operator.prefs[]":         {typ: "text"},
	"persona.Persona.summary":          {typ: "text"},
	"persona.Persona.values[]":         {typ: "text"},
	"persona.Persona.never[]":          {typ: "text"},
	"persona.Trait.practice":           {typ: "text"},
	"persona.Mood.text":                {typ: "text"},
	"persona.Section.rules[]":          {typ: "text"},
	"persona.Lines.good[]":             {typ: "text"},
	"persona.Lines.bad[]":              {typ: "text"},
	"conversation.Settings.sources":    {ref: setup.KindSource},
	"voice.Settings.system_lines":      {keys: []string{"stt_down", "tts_down"}},
	"voice.Settings.system_lines[]":    {typ: "text"},
	"voice.TTS.key":                    {secret: true},
	"voice.TTS.provider":               {sug: []string{voice.ElevenLabs}},
	"voice.STT.provider":               {sug: []string{voice.ElevenLabs, voice.Deepgram}},
	"voice.TTS.model":                  {sug: []string{"eleven_v4_turbo", "eleven_v4", "eleven_flash_v2_5", "eleven_multilingual_v2"}},
	"voice.TTS.line_model":             {sug: []string{"eleven_v4", "eleven_v4_turbo", "eleven_multilingual_v2"}},
	"voice.STT.live_model":             {sug: []string{"scribe_v3_live", "nova-3"}},
	"voice.STT.model":                  {sug: []string{"scribe_v2", "nova-3"}},
	"voice.STT.key":                    {secret: true},
	"telegram.Settings.api_hash":       {secret: true},
	"persona.PulseFeed.creds":          {secret: true},
	"persona.PulseFeed.url":            {sug: []string{"tls://"}},
	"signin.SSOProvider.client_secret": {secret: true},
	"settings.MCPServer.type":          {enum: []string{string(settings.TransportStdio), string(settings.TransportHTTP), string(settings.TransportSSE), string(settings.TransportWS)}},
	"settings.MCPServer.timeout":       {label: "Timeout (ms)"},
	"settings.MCPServer.alwaysLoad":    {label: "Always load"},
	"settings.MCPServer.headersHelper": {label: "Headers helper"},
}

// forms names the type each kind decodes into (setup.Read).
var forms = map[string]any{
	setup.KindOperator:                   persona.Operator{},
	setup.KindPersona:                    persona.Persona{},
	setup.KindSource:                     front.Source{},
	setup.KindStatusField:                front.StatusField{},
	setup.KindPhraseList:                 setup.PhraseList{},
	setup.KindMCPServer:                  tools.Server{},
	setup.KindRoutine:                    brain.Routine{},
	setup.KindSSOProvider:                signin.SSOProvider{},
	"settings/" + setup.SettingsFront:    front.Settings{},
	"settings/" + setup.SettingsBrain:    brain.Settings{},
	"settings/" + setup.SettingsConvs:    conversation.Settings{},
	"settings/" + setup.SettingsVoice:    voice.Settings{},
	"settings/" + setup.SettingsTelegram: telegram.Settings{},
	"settings/" + setup.SettingsSignIn:   signin.Settings{},
	"settings/" + setup.SettingsMemory:   memory.Settings{},
	"settings/" + setup.SettingsTopics:   applog.TopicSettings{},
}

var durationType = reflect.TypeFor[time.Duration]()

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: formgen <out.json>")
		os.Exit(2)
	}
	for _, k := range setup.Kinds {
		if _, ok := forms[k]; !ok && k != setup.KindSettings {
			fail("kind %q has no form", k)
		}
	}
	g := &gen{docs: map[string]map[string]string{}}
	out := map[string]Field{}
	for k, v := range forms {
		t := reflect.TypeOf(v)
		f := g.typ(t, "", nil)
		f.Label = k
		out[k] = f
	}
	if g.err != nil {
		fail("%v", g.err)
	}
	keys := make([]string, 0, len(out))
	for k := range out {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	b.WriteString("{\n")
	for i, k := range keys {
		v, err := json.Marshal(out[k])
		if err != nil {
			fail("%v", err)
		}
		fmt.Fprintf(&b, "  %q: %s", k, v)
		if i < len(keys)-1 {
			b.WriteString(",")
		}
		b.WriteString("\n")
	}
	b.WriteString("}\n")
	if err := os.WriteFile(os.Args[1], []byte(b.String()), 0o644); err != nil { //nolint:gosec // a generated source file
		fail("%v", err)
	}
}

func fail(f string, a ...any) {
	fmt.Fprintf(os.Stderr, "formgen: "+f+"\n", a...)
	os.Exit(1)
}

type gen struct {
	docs map[string]map[string]string // package path → "Type.Field" → doc
	err  error
}

// name is a type's short name, "front.Settings".
func name(t reflect.Type) string {
	p := t.PkgPath()
	return p[strings.LastIndex(p, "/")+1:] + "." + t.Name()
}

func (g *gen) typ(t reflect.Type, at string, stack []reflect.Type) Field {
	if t == durationType {
		return Field{Type: "duration"}
	}
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t == reflect.TypeFor[tools.Server]() {
		f := g.typ(reflect.TypeFor[settings.MCPServer](), at, stack)
		f.Fields = append([]Field{{Key: "for", Label: "Available for", Type: "list", Optional: true,
			Doc:  "Who may use it. The brain's sessions get every server ticked Brain; workers (Claude Code in its own folder) every one ticked Workers.",
			Item: &Field{Type: "string", Enum: tools.Uses, Labels: map[string]string{tools.ForBrain: "Brain", tools.ForWorkers: "Workers (Claude Code)"}}}}, f.Fields...)
		f.Fields = append([]Field{{Key: "summary", Label: "What it is", Type: "string", Optional: true,
			Doc: "For the assistant, in a few words: \"Spotify playback and listening history\". The Front lists the brain's services by it."}}, f.Fields...)
		f.Fields = append(f.Fields, Field{Key: "deny", Label: "Denied tools", Type: "list", Optional: true,
			Doc: "Tools of the server, by their own name (delete_item), that sessions may not call.", Item: &Field{Type: "string"}})
		return f
	}
	switch t.Kind() {
	case reflect.String:
		return Field{Type: "string"}
	case reflect.Bool:
		return Field{Type: "bool"}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return Field{Type: "int"}
	case reflect.Float32, reflect.Float64:
		return Field{Type: "number"}
	case reflect.Slice:
		item := g.typ(t.Elem(), at+"[]", stack)
		return Field{Type: "list", Item: &item}
	case reflect.Map:
		if t.Key().Kind() != reflect.String {
			return Field{Type: "json"}
		}
		item := g.typ(t.Elem(), at+"[]", stack)
		return Field{Type: "map", Item: &item}
	case reflect.Struct:
		n := 0
		for _, s := range stack {
			if s == t {
				n++
			}
		}
		if n >= 1 { // one nested level of a recursive type (a fallback's fallback is JSON)
			return Field{Type: "json"}
		}
		return Field{Type: "object", Fields: g.fields(t, append(stack, t))}
	}
	return Field{Type: "json"}
}

func (g *gen) fields(t reflect.Type, stack []reflect.Type) []Field {
	var out []Field
	for i := range t.NumField() {
		sf := t.Field(i)
		if !sf.IsExported() {
			continue
		}
		tag := sf.Tag.Get("json")
		key, opts, _ := strings.Cut(tag, ",")
		if key == "-" {
			continue
		}
		if sf.Anonymous && key == "" {
			out = append(out, g.fields(sf.Type, stack)...)
			continue
		}
		if key == "" {
			key = sf.Name
		}
		id := name(t) + "." + key
		f := g.typ(sf.Type, id, stack)
		f.Key, f.Label, f.Doc = key, label(key), g.doc(t, sf.Name)
		f.Optional = strings.Contains(","+opts+",", ",omitempty,") || strings.Contains(","+opts+",", ",omitzero,")
		apply(&f, overrides[id])
		if f.Item != nil {
			apply(f.Item, overrides[id+"[]"])
		}
		out = append(out, f)
	}
	return out
}

func apply(f *Field, o override) {
	if o.typ != "" {
		f.Type = o.typ
	}
	if o.enum != nil {
		f.Enum = o.enum
	}
	if o.sug != nil {
		f.Suggest = o.sug
	}
	if o.ref != "" {
		f.Ref = o.ref
	}
	if o.label != "" {
		f.Label = o.label
	}
	if o.keys != nil {
		f.Keys = o.keys
	}
	f.Secret = f.Secret || o.secret
}

var words = map[string]string{"id": "ID", "usd": "USD", "mcp": "MCP", "url": "URL", "stt": "STT", "tts": "TTS", "api": "API",
	"jit": "JIT", "sso": "SSO", "dc": "DC", "expr": "Expression", "doc": "Description"}

// label makes a key readable: "max_budget_usd" is "Max budget USD".
func label(key string) string {
	parts := strings.Split(key, "_")
	for i, p := range parts {
		if w, ok := words[p]; ok {
			parts[i] = w
		} else if i == 0 {
			r := []rune(p)
			r[0] = unicode.ToUpper(r[0])
			parts[i] = string(r)
		}
	}
	return strings.Join(parts, " ")
}

// doc returns a field's doc comment, without the leading field name: "Model
// is the session's model" reads "The session's model".
func (g *gen) doc(t reflect.Type, field string) string {
	docs, ok := g.docs[t.PkgPath()]
	if !ok {
		docs = g.parse(t.PkgPath())
		g.docs[t.PkgPath()] = docs
	}
	d := strings.Join(strings.Fields(docs[t.Name()+"."+field]), " ")
	if rest, ok := strings.CutPrefix(d, field+" "); ok {
		for _, verb := range []string{"is ", "are "} {
			rest = strings.TrimPrefix(rest, verb)
		}
		if rest != "" {
			r := []rune(rest)
			r[0] = unicode.ToUpper(r[0])
			d = string(r)
		}
	}
	return d
}

func (g *gen) parse(path string) map[string]string {
	out := map[string]string{}
	wd, _ := os.Getwd()
	p, err := build.Import(path, wd, 0)
	if err != nil {
		g.err = fmt.Errorf("find %s: %w", path, err)
		return out
	}
	fs := token.NewFileSet()
	for _, file := range p.GoFiles {
		f, err := parser.ParseFile(fs, p.Dir+"/"+file, nil, parser.ParseComments)
		if err != nil {
			g.err = err
			return out
		}
		for _, d := range f.Decls {
			gd, ok := d.(*ast.GenDecl)
			if !ok {
				continue
			}
			for _, s := range gd.Specs {
				ts, ok := s.(*ast.TypeSpec)
				if !ok {
					continue
				}
				st, ok := ts.Type.(*ast.StructType)
				if !ok {
					continue
				}
				for _, fl := range st.Fields.List {
					text := fl.Doc.Text()
					if text == "" && fl.Comment != nil {
						text = fl.Comment.Text()
					}
					for _, n := range fl.Names {
						out[ts.Name.Name+"."+n.Name] = text
					}
				}
			}
		}
	}
	return out
}
