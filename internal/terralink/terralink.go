// Package terralink serves Wisp's configuration as a Terralink Link
// ("Terraform" in docs/console.md), so that it can be managed with
// Terraform through the shared terralink provider: one resource type per
// configuration kind, prompts and secrets.
//
// The Link adds no write path of its own: handlers call the same stores as
// the API, so every write is checked against the whole setup, checks the
// revision (sent back as If-Match), and is recorded in the change feed.
package terralink

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/terraform-provider-terralink/sdk/gateway"
	"github.com/aurimasniekis/terraform-provider-terralink/sdk/link"
	"github.com/aurimasniekis/terraform-provider-terralink/sdk/schema"

	"github.com/aurimasniekis/go-wisp/internal/config"
	"github.com/aurimasniekis/go-wisp/internal/prompts"
	"github.com/aurimasniekis/go-wisp/internal/secrets"
)

// ID is the Link's id: tl_wisp_<type> in Terraform.
const ID = "wisp"

// Version is the contract version; any change to the definitions needs a
// new one.
const Version = "0.1.0"

// Stores are what the Link calls.
type Stores struct {
	Config  *config.Store
	Prompts *prompts.Store
	// Secrets is nil without a key-encryption key: the secret type then
	// fails every call.
	Secrets *secrets.Store
	// Kinds are the configuration kinds, one resource type each.
	Kinds []string
	// Actor names who writes, from the request's context.
	Actor func(ctx context.Context) string
}

// New builds the frozen Link.
func New(s Stores) (*link.Frozen, error) {
	if s.Actor == nil {
		s.Actor = func(context.Context) string { return "terraform" }
	}
	l := link.New(link.Info{
		ID:      ID,
		Name:    "Wisp Link",
		Version: Version,
		Summary: "Manages Wisp's configuration: operators, personas, sources, status fields, abilities, phrase lists, MCP servers, routines, settings, prompts and secrets.",
		AuthNotesMD: "Create a Wisp API token and send it as `Authorization: Bearer <token>` in the provider block `headers`. " +
			"The endpoint is the Wisp API prefix, for example `https://wisp.example.com/api/v1`.",
	})
	for _, k := range s.Kinds {
		if err := l.Resource(k, resourceSchema(k), &resources{kind: k, s: s}); err != nil {
			return nil, err
		}
	}
	if err := l.Resource("prompt", promptSchema(), &promptHandler{s: s}); err != nil {
		return nil, err
	}
	if err := l.Resource("secret", secretSchema(), &secretHandler{s: s}); err != nil {
		return nil, err
	}
	return l.Freeze()
}

// Handler serves the frozen Link under prefix (the API prefix). Discovery
// and schemas describe types only and are served to anyone; authenticate
// guards every other call.
func Handler(f *link.Frozen, prefix string, authenticate func(http.Handler) http.Handler) (http.Handler, error) {
	g, err := gateway.New([]*link.Frozen{f}, gateway.WithPathPrefix(prefix))
	if err != nil {
		return nil, err
	}
	guarded := authenticate(g)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && isDescription(strings.TrimPrefix(r.URL.Path, prefix)) {
			g.ServeHTTP(w, r)
			return
		}
		guarded.ServeHTTP(w, r)
	}), nil
}

func isDescription(p string) bool {
	return p == "/.well-known/terralink" || strings.HasSuffix(p, "/schema") || strings.Contains(p, "/schemas/")
}

// mapErr turns a store error into a Link error the provider understands.
func mapErr(err error) error {
	if err == nil {
		return nil
	}
	var le *link.Error
	if errors.As(err, &le) {
		return err
	}
	msg := err.Error()
	var ae *apperr.Error
	if errors.As(err, &ae) {
		msg = ae.Message
	}
	switch apperr.CodeOf(err) {
	case apperr.CodeNotFound:
		return link.NotFound("%s", msg)
	case apperr.CodeInvalid:
		return link.InvalidArgument("", "Wisp rejected the value", msg)
	case apperr.CodeAlreadyExists, apperr.CodeConflict, apperr.CodePrecondition, apperr.CodePreconditionRequired:
		return link.Conflict("%s", msg)
	case apperr.CodeUnavailable:
		return link.Unavailable(0, "%s", msg)
	}
	return err
}

func i64(v int64) *int64 { return &v }

func decode(o interface{ Decode(any) error }, v any, what string) error {
	if err := o.Decode(v); err != nil {
		return link.InvalidArgument("", "Malformed "+what, err.Error())
	}
	return nil
}

// --- configuration resources ---

var kindDocs = map[string]string{
	"operator":     "Someone the assistant talks to: name, how to call them, persona, time zone.",
	"persona":      "A personality. The id base holds the base personality every persona is merged onto.",
	"source":       "A way the assistant talks: a chat, voice notes, calls, the desktop companion, the web.",
	"status_field": "A field of the operator's status, such as place or activity.",
	"ability":      "Something the brain can be asked to do.",
	"phrase_list":  "The unsayable or register phrase list (ids unsayable and register).",
	"mcp_server":   "An MCP server brain sessions can be given, with secrets referred to as ${NAME} and tools to deny.",
	"routine":      "A standing routine that starts brain sessions on a schedule or an event.",
	"sso_provider": "An OpenID Connect provider for console sign-in, with its client secret referred to as ${NAME}.",
	"settings":     "A settings document: front, brain, conversations, voice, telegram or sign_in.",
}

func resourceSchema(kind string) schema.Resource {
	return schema.Resource{
		Docs: schema.Docs{
			Summary:       "A Wisp " + strings.ReplaceAll(kind, "_", " ") + ".",
			DescriptionMD: kindDocs[kind] + " The document is the resource's JSON, as the console's configuration pages show it; every change is checked against the whole setup.",
			Category:      "Configuration",
		},
		Identity:  schema.Identity{Attributes: []string{"id"}, ImportIDDescription: "the resource's id"},
		Lifecycle: schema.Lifecycle{Update: true, Import: true},
		Attributes: map[string]*schema.Attribute{
			"id": {Type: schema.TypeString, Required: true, ReplaceOnChange: true, Description: "The resource's id.",
				Validators: &schema.Validators{Pattern: `^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`}},
			"document": {Type: schema.TypeString, Required: true, Description: "The resource's JSON document (use jsonencode)."},
			"position": {Type: schema.TypeInt64, Optional: true, Computed: true, KeepPrior: &schema.KeepPrior{},
				Description: "Order among resources of the kind. Unset: a new one goes last and an existing one keeps its place.",
				Validators:  &schema.Validators{Min: i64(0)}},
			"revision": {Type: schema.TypeInt64, Computed: true, Description: "Revision Wisp increments on every change; sent as If-Match."},
		},
	}
}

type resourceState struct {
	ID       string `json:"id"`
	Document string `json:"document"`
	Position int64  `json:"position"`
	Revision int64  `json:"revision"`
}

type resourcePlan struct {
	ID       string `json:"id"`
	Document string `json:"document"`
	Position *int64 `json:"position"`
}

func toState(r config.Resource) resourceState {
	return resourceState{ID: r.ID, Document: string(r.Doc), Position: int64(r.Position), Revision: r.Revision}
}

type resources struct {
	kind string
	s    Stores
}

func (h *resources) write(ctx context.Context, p resourcePlan, ifMatch int64, keep int64) (resourceState, error) {
	if !json.Valid([]byte(p.Document)) {
		return resourceState{}, link.InvalidArgument("/document", "Not JSON", "the document must be a JSON object (use jsonencode)")
	}
	pos := keep
	switch {
	case p.Position != nil:
		pos = *p.Position
	case ifMatch == 0:
		all, err := h.s.Config.List(ctx, h.kind)
		if err != nil {
			return resourceState{}, err
		}
		for _, r := range all {
			pos = max(pos, int64(r.Position)+1)
		}
	}
	rs, err := h.s.Config.Apply(ctx, h.s.Actor(ctx), config.Write{Kind: h.kind, ID: p.ID, Doc: json.RawMessage(p.Document),
		Position: int(pos), IfMatch: ifMatch, Create: ifMatch == 0})
	if err != nil {
		return resourceState{}, mapErr(err)
	}
	return toState(rs[0]), nil
}

func (h *resources) Create(ctx context.Context, req *link.CreateRequest) (*link.CreateResponse, error) {
	var p resourcePlan
	if err := decode(req.Planned, &p, h.kind); err != nil {
		return nil, err
	}
	st, err := h.write(ctx, p, 0, 0)
	if err != nil {
		return nil, err
	}
	return &link.CreateResponse{State: st}, nil
}

func (h *resources) Read(ctx context.Context, req *link.ReadRequest) (*link.ReadResponse, error) {
	id, _ := req.Prior.String("id")
	r, err := h.s.Config.Get(ctx, h.kind, id)
	if err != nil {
		return nil, mapErr(err)
	}
	return &link.ReadResponse{State: toState(r)}, nil
}

func (h *resources) Update(ctx context.Context, req *link.UpdateRequest) (*link.UpdateResponse, error) {
	var p resourcePlan
	if err := decode(req.Planned, &p, h.kind); err != nil {
		return nil, err
	}
	var prior resourceState
	if err := decode(req.Prior, &prior, "prior state"); err != nil {
		return nil, err
	}
	st, err := h.write(ctx, p, prior.Revision, prior.Position)
	if err != nil {
		return nil, err
	}
	return &link.UpdateResponse{State: st}, nil
}

func (h *resources) Delete(ctx context.Context, req *link.DeleteRequest) error {
	var prior resourceState
	if err := decode(req.Prior, &prior, "prior state"); err != nil {
		return err
	}
	_, err := h.s.Config.Apply(ctx, h.s.Actor(ctx), config.Write{Kind: h.kind, ID: prior.ID, Delete: true, IfMatch: prior.Revision})
	return mapErr(err)
}

func (h *resources) Import(ctx context.Context, req *link.ImportRequest) (*link.ImportResponse, error) {
	r, err := h.s.Config.Get(ctx, h.kind, req.ID)
	if err != nil {
		return nil, mapErr(err)
	}
	return &link.ImportResponse{State: toState(r)}, nil
}

// --- prompts ---

func promptSchema() schema.Resource {
	return schema.Resource{
		Docs: schema.Docs{
			Summary: "A Wisp prompt's published text.",
			DescriptionMD: "Manages the latest published version of a prompt (front or brain). Each change publishes a new version; " +
				"the console keeps the history, diffs and rollback. Creating one for a prompt Wisp already has publishes the body as its next version. " +
				"Deleting it only stops managing it: Wisp keeps the prompt.",
			Category: "Prompts",
		},
		Identity:  schema.Identity{Attributes: []string{"id"}, ImportIDDescription: "the prompt's id (front or brain)"},
		Lifecycle: schema.Lifecycle{Update: true, Import: true},
		Attributes: map[string]*schema.Attribute{
			"id":       {Type: schema.TypeString, Required: true, ReplaceOnChange: true, Description: "The prompt's id: front or brain."},
			"body":     {Type: schema.TypeString, Required: true, Description: "The prompt's text.", Validators: &schema.Validators{MinLength: i64(1), MaxLength: i64(prompts.MaxBody)}},
			"notes":    {Type: schema.TypeString, Optional: true, Description: "A note for the version this publishes."},
			"version":  {Type: schema.TypeInt64, Computed: true, Description: "The published version number."},
			"revision": {Type: schema.TypeInt64, Computed: true, Description: "The prompt's revision."},
		},
	}
}

type promptState struct {
	ID       string  `json:"id"`
	Body     string  `json:"body"`
	Notes    *string `json:"notes"`
	Version  int64   `json:"version"`
	Revision int64   `json:"revision"`
}

type promptHandler struct{ s Stores }

func (h *promptHandler) state(ctx context.Context, id string, notes *string) (promptState, error) {
	p, err := h.s.Prompts.Get(ctx, id)
	if err != nil {
		return promptState{}, mapErr(err)
	}
	if p.Latest == nil {
		return promptState{}, link.NotFound("prompt %q has no published version", id)
	}
	return promptState{ID: id, Body: p.Latest.Body, Notes: notes, Version: int64(p.Latest.Number), Revision: p.Revision}, nil
}

func (h *promptHandler) publish(ctx context.Context, planned interface{ Decode(any) error }) (promptState, error) {
	var p promptState
	if err := decode(planned, &p, "prompt"); err != nil {
		return p, err
	}
	notes := ""
	if p.Notes != nil {
		notes = *p.Notes
	}
	if _, err := h.s.Prompts.PublishBody(ctx, h.s.Actor(ctx), p.ID, p.Body, or(notes, "from Terraform")); err != nil {
		return p, mapErr(err)
	}
	return h.state(ctx, p.ID, p.Notes)
}

func (h *promptHandler) Create(ctx context.Context, req *link.CreateRequest) (*link.CreateResponse, error) {
	st, err := h.publish(ctx, req.Planned)
	if err != nil {
		return nil, err
	}
	return &link.CreateResponse{State: st}, nil
}

func (h *promptHandler) Read(ctx context.Context, req *link.ReadRequest) (*link.ReadResponse, error) {
	var prior promptState
	if err := decode(req.Prior, &prior, "prior state"); err != nil {
		return nil, err
	}
	st, err := h.state(ctx, prior.ID, prior.Notes)
	if err != nil {
		return nil, err
	}
	return &link.ReadResponse{State: st}, nil
}

func (h *promptHandler) Update(ctx context.Context, req *link.UpdateRequest) (*link.UpdateResponse, error) {
	st, err := h.publish(ctx, req.Planned)
	if err != nil {
		return nil, err
	}
	return &link.UpdateResponse{State: st}, nil
}

func (h *promptHandler) Delete(context.Context, *link.DeleteRequest) error { return nil }

func (h *promptHandler) Import(ctx context.Context, req *link.ImportRequest) (*link.ImportResponse, error) {
	st, err := h.state(ctx, req.ID, nil)
	if err != nil {
		return nil, err
	}
	return &link.ImportResponse{State: st}, nil
}

// --- secrets ---

func secretSchema() schema.Resource {
	return schema.Resource{
		Docs: schema.Docs{
			Summary: "A Wisp secret, such as a token an MCP server refers to as ${NAME}.",
			DescriptionMD: "The value is write-only: it is sent to Wisp, sealed there, and never kept in state or plans. " +
				"Bump `value_version` to send a new value.",
			Category: "Secrets",
		},
		Identity:  schema.Identity{Attributes: []string{"id"}, ImportIDDescription: "the secret's name"},
		Lifecycle: schema.Lifecycle{Update: true, Import: true},
		Attributes: map[string]*schema.Attribute{
			"id": {Type: schema.TypeString, Required: true, ReplaceOnChange: true, Description: "The secret's name, as ${NAME} refers to it.",
				Validators: &schema.Validators{Pattern: `^[A-Za-z_][A-Za-z0-9_]{0,127}$`}},
			"description":   {Type: schema.TypeString, Optional: true, Description: "What it is for."},
			"value":         {Type: schema.TypeString, Optional: true, WriteOnly: true, Sensitive: true, Description: "The value; write-only. Required to create, and sent again whenever value_version changes."},
			"value_version": {Type: schema.TypeInt64, Required: true, Description: "Bump it to send a new value.", Validators: &schema.Validators{Min: i64(1)}},
			"version":       {Type: schema.TypeInt64, Computed: true, Description: "How many values Wisp has had for it."},
			"revision":      {Type: schema.TypeInt64, Computed: true, Description: "Revision Wisp increments on every change; sent as If-Match."},
		},
	}
}

type secretState struct {
	ID           string  `json:"id"`
	Description  *string `json:"description"`
	ValueVersion int64   `json:"value_version"`
	Version      int64   `json:"version"`
	Revision     int64   `json:"revision"`
}

type secretHandler struct{ s Stores }

func (h *secretHandler) store() (*secrets.Store, error) {
	if h.s.Secrets == nil {
		return nil, link.Unavailable(0, "secrets are off: start wisp serve with a key-encryption key")
	}
	return h.s.Secrets, nil
}

func (h *secretHandler) put(ctx context.Context, cfg, planned interface {
	Decode(any) error
	String(string) (string, bool)
}, ifMatch int64, sendValue bool) (secretState, error) {
	st, err := h.store()
	if err != nil {
		return secretState{}, err
	}
	var p secretState
	if err := decode(planned, &p, "secret"); err != nil {
		return p, err
	}
	put := secrets.Put{Name: p.ID, IfMatch: ifMatch}
	if p.Description != nil {
		put.Description = *p.Description
	}
	if sendValue {
		v, ok := cfg.String("value")
		if !ok {
			return p, link.InvalidArgument("/value", "No value", "the value is required")
		}
		put.Value = &v
	}
	s, err := st.Put(ctx, h.s.Actor(ctx), put)
	if err != nil {
		return p, mapErr(err)
	}
	p.Version, p.Revision = s.Version, s.Revision
	return p, nil
}

func (h *secretHandler) Create(ctx context.Context, req *link.CreateRequest) (*link.CreateResponse, error) {
	st, err := h.put(ctx, req.Config, req.Planned, 0, true)
	if err != nil {
		return nil, err
	}
	return &link.CreateResponse{State: st}, nil
}

func (h *secretHandler) Read(ctx context.Context, req *link.ReadRequest) (*link.ReadResponse, error) {
	st, err := h.store()
	if err != nil {
		return nil, err
	}
	var prior secretState
	if err := decode(req.Prior, &prior, "prior state"); err != nil {
		return nil, err
	}
	s, err := st.Get(ctx, prior.ID)
	if err != nil {
		return nil, mapErr(err)
	}
	prior.Version, prior.Revision = s.Version, s.Revision
	if prior.Description != nil || s.Description != "" {
		prior.Description = &s.Description
	}
	return &link.ReadResponse{State: prior}, nil
}

func (h *secretHandler) Update(ctx context.Context, req *link.UpdateRequest) (*link.UpdateResponse, error) {
	var prior secretState
	if err := decode(req.Prior, &prior, "prior state"); err != nil {
		return nil, err
	}
	st, err := h.put(ctx, req.Config, req.Planned, prior.Revision, link.VersionChanged(req.Prior, req.Planned, "value_version"))
	if err != nil {
		return nil, err
	}
	return &link.UpdateResponse{State: st}, nil
}

func (h *secretHandler) Delete(ctx context.Context, req *link.DeleteRequest) error {
	st, err := h.store()
	if err != nil {
		return err
	}
	var prior secretState
	if err := decode(req.Prior, &prior, "prior state"); err != nil {
		return err
	}
	return mapErr(st.Delete(ctx, prior.ID, prior.Revision))
}

func (h *secretHandler) Import(ctx context.Context, req *link.ImportRequest) (*link.ImportResponse, error) {
	st, err := h.store()
	if err != nil {
		return nil, err
	}
	s, err := st.Get(ctx, req.ID)
	if err != nil {
		return nil, mapErr(err)
	}
	d := s.Description
	// The value is never read back: after an import, the next apply sends
	// the configured value once its version differs.
	return &link.ImportResponse{State: secretState{ID: s.Name, Description: &d, Version: s.Version, Revision: s.Revision}}, nil
}

func or(s, def string) string {
	if s == "" {
		return def
	}
	return s
}
