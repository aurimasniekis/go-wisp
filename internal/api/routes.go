package api

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/danielgtaylor/huma/v2"

	"github.com/aurimasniekis/go-wisp/internal/config"
	"github.com/aurimasniekis/go-wisp/internal/conversation"
	"github.com/aurimasniekis/go-wisp/internal/feedback"
	"github.com/aurimasniekis/go-wisp/internal/prompts"
	"github.com/aurimasniekis/go-wisp/internal/secrets"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

func op(id, method, path, summary string, tags ...string) huma.Operation {
	return huma.Operation{OperationID: id, Method: method, Path: path, Summary: summary, Tags: tags}
}

type body[T any] struct {
	Body T
}

type tagged[T any] struct {
	ETag string `header:"ETag"`
	Body T
}

type list[T any] struct {
	Items []T `json:"items"`
	// NextBefore pages back: pass it as before for the next page.
	NextBefore string `json:"next_before,omitempty"`
}

type IfMatchHeader struct {
	IfMatch string `header:"If-Match" doc:"The revision this change is based on (the ETag of a read)"`
}

// --- system ---

// System is what the server says about itself.
type System struct {
	Version       string        `json:"version"`
	Seeded        *setup.Seeded `json:"seeded,omitempty"`
	SchemaVersion int64         `json:"schema_version"`
	Secrets       bool          `json:"secrets" doc:"Whether secrets can be stored (a key-encryption key is loaded)"`
	Actor         string        `json:"actor"`
	Kinds         []string      `json:"kinds"`
}

func registerSystem(a huma.API, d *Deps) {
	huma.Register(a, op("get-system", http.MethodGet, "/system", "The server and its setup", "System"),
		func(ctx context.Context, _ *struct{}) (*body[System], error) {
			s := System{Version: d.Version, Secrets: d.Secrets != nil, Actor: Actor(ctx), Kinds: d.Kinds}
			if info, err := setup.Info(ctx, d.DB); err == nil {
				s.Seeded = &info
			}
			v, err := d.DB.SchemaVersion(ctx)
			s.SchemaVersion = v
			return &body[System]{s}, fail(err)
		})
}

// --- configuration resources ---

type KindPath struct {
	Kind string `path:"kind" doc:"The resource kind"`
}

type ResourcePath struct {
	Kind string `path:"kind" doc:"The resource kind"`
	ID   string `path:"id"`
}

// PutResource is a resource's new document.
type PutResource struct {
	// Position orders it among its kind; omitted keeps it, or puts a new
	// resource last.
	Position *int `json:"position,omitempty"`
	Doc      any  `json:"doc" doc:"The resource's document: its fields depend on the kind"`
}

func (d *Deps) kind(k string) error {
	if !slices.Contains(d.Kinds, k) {
		return humaProblem(apperr.New(apperr.CodeNotFound, "no resource kind %q", k))
	}
	return nil
}

func humaProblem(err error) error { return fail(err) }

func registerConfig(a huma.API, d *Deps) {
	huma.Register(a, op("list-resources", http.MethodGet, "/config/{kind}", "The resources of a kind, in order", "Configuration"),
		func(ctx context.Context, in *KindPath) (*body[list[config.Resource]], error) {
			if err := d.kind(in.Kind); err != nil {
				return nil, err
			}
			rs, err := d.Config.List(ctx, in.Kind)
			if rs == nil {
				rs = []config.Resource{}
			}
			return &body[list[config.Resource]]{list[config.Resource]{Items: rs}}, fail(err)
		})
	huma.Register(a, op("get-resource", http.MethodGet, "/config/{kind}/{id}", "One resource", "Configuration"),
		func(ctx context.Context, in *ResourcePath) (*tagged[config.Resource], error) {
			if err := d.kind(in.Kind); err != nil {
				return nil, err
			}
			r, err := d.Config.Get(ctx, in.Kind, in.ID)
			if err != nil {
				return nil, fail(err)
			}
			return &tagged[config.Resource]{etag(r.Revision), r}, nil
		})
	type putIn struct {
		ResourcePath
		IfMatchHeader
		Body PutResource
	}
	huma.Register(a, op("put-resource", http.MethodPut, "/config/{kind}/{id}",
		"Create a resource (without If-Match) or change one (with it). The whole setup must stay valid.", "Configuration"),
		func(ctx context.Context, in *putIn) (*tagged[config.Resource], error) {
			if err := d.kind(in.Kind); err != nil {
				return nil, err
			}
			rev, err := revision(in.IfMatch)
			if err != nil {
				return nil, err
			}
			doc, err := json.Marshal(in.Body.Doc)
			if err != nil {
				return nil, fail(apperr.New(apperr.CodeInvalid, "doc: %v", err))
			}
			w := config.Write{Kind: in.Kind, ID: in.ID, Doc: doc, IfMatch: rev, Create: rev == 0}
			switch {
			case in.Body.Position != nil:
				w.Position = *in.Body.Position
			case rev != 0:
				cur, err := d.Config.Get(ctx, in.Kind, in.ID)
				if err != nil {
					return nil, fail(err)
				}
				w.Position = cur.Position
			default:
				all, err := d.Config.List(ctx, in.Kind)
				if err != nil {
					return nil, fail(err)
				}
				for _, r := range all {
					w.Position = max(w.Position, r.Position+1)
				}
			}
			rs, err := d.Config.Apply(ctx, Actor(ctx), w)
			if err != nil {
				return nil, fail(err)
			}
			return &tagged[config.Resource]{etag(rs[0].Revision), rs[0]}, nil
		})
	type delIn struct {
		ResourcePath
		IfMatchHeader
	}
	huma.Register(a, op("delete-resource", http.MethodDelete, "/config/{kind}/{id}", "Delete a resource. The whole setup must stay valid.", "Configuration"),
		func(ctx context.Context, in *delIn) (*struct{}, error) {
			if err := d.kind(in.Kind); err != nil {
				return nil, err
			}
			rev, err := requireRevision(in.IfMatch)
			if err != nil {
				return nil, err
			}
			_, err = d.Config.Apply(ctx, Actor(ctx), config.Write{Kind: in.Kind, ID: in.ID, Delete: true, IfMatch: rev})
			return nil, fail(err)
		})
}

// --- prompts ---

type PromptPath struct {
	ID string `path:"id"`
}

// Draft is a draft's text.
type Draft struct {
	Body  string `json:"body" maxLength:"204800"`
	Notes string `json:"notes,omitempty" maxLength:"2000"`
}

// Diff is the line diff of two versions.
type Diff struct {
	From  string         `json:"from"`
	To    string         `json:"to"`
	Lines []prompts.Line `json:"lines"`
}

func registerPrompts(a huma.API, d *Deps) {
	huma.Register(a, op("list-prompts", http.MethodGet, "/prompts", "Every prompt with its draft and latest version", "Prompts"),
		func(ctx context.Context, _ *struct{}) (*body[list[prompts.Prompt]], error) {
			ps, err := d.Prompts.List(ctx)
			return &body[list[prompts.Prompt]]{list[prompts.Prompt]{Items: ps}}, fail(err)
		})
	huma.Register(a, op("get-prompt", http.MethodGet, "/prompts/{id}", "A prompt with all its versions", "Prompts"),
		func(ctx context.Context, in *PromptPath) (*tagged[prompts.Prompt], error) {
			p, err := d.Prompts.Get(ctx, in.ID)
			if err != nil {
				return nil, fail(err)
			}
			return &tagged[prompts.Prompt]{etag(p.Revision), p}, nil
		})
	type draftIn struct {
		PromptPath
		IfMatch string `header:"If-Match" doc:"The draft's revision; absent to start a draft"`
		Body    Draft
	}
	huma.Register(a, op("save-prompt-draft", http.MethodPut, "/prompts/{id}/draft", "Start or save the prompt's draft", "Prompts"),
		func(ctx context.Context, in *draftIn) (*tagged[prompts.Version], error) {
			rev, err := revision(in.IfMatch)
			if err != nil {
				return nil, err
			}
			v, err := d.Prompts.SaveDraft(ctx, Actor(ctx), in.ID, in.Body.Body, in.Body.Notes, rev)
			if err != nil {
				return nil, fail(err)
			}
			return &tagged[prompts.Version]{etag(v.Revision), v}, nil
		})
	type draftRev struct {
		PromptPath
		IfMatch string `header:"If-Match" doc:"The draft's revision"`
	}
	huma.Register(a, op("discard-prompt-draft", http.MethodDelete, "/prompts/{id}/draft", "Discard the draft", "Prompts"),
		func(ctx context.Context, in *draftRev) (*struct{}, error) {
			rev, err := requireRevision(in.IfMatch)
			if err != nil {
				return nil, err
			}
			return nil, fail(d.Prompts.DiscardDraft(ctx, Actor(ctx), in.ID, rev))
		})
	huma.Register(a, op("publish-prompt", http.MethodPost, "/prompts/{id}/publish",
		"Publish the draft as the next version; running sessions pick it up when they start again", "Prompts"),
		func(ctx context.Context, in *draftRev) (*body[prompts.Version], error) {
			rev, err := requireRevision(in.IfMatch)
			if err != nil {
				return nil, err
			}
			v, err := d.Prompts.Publish(ctx, Actor(ctx), in.ID, rev)
			return &body[prompts.Version]{v}, fail(err)
		})
	type rollbackIn struct {
		PromptPath
		Body struct {
			Version string `json:"version" doc:"The id of the version to publish again"`
		}
	}
	huma.Register(a, op("rollback-prompt", http.MethodPost, "/prompts/{id}/rollback", "Publish an earlier version's text again", "Prompts"),
		func(ctx context.Context, in *rollbackIn) (*body[prompts.Version], error) {
			v, err := d.Prompts.Rollback(ctx, Actor(ctx), in.ID, in.Body.Version)
			return &body[prompts.Version]{v}, fail(err)
		})
	type diffIn struct {
		PromptPath
		From string `query:"from" required:"true" doc:"A version id"`
		To   string `query:"to" required:"true" doc:"A version id"`
	}
	huma.Register(a, op("diff-prompt", http.MethodGet, "/prompts/{id}/diff", "The line diff of two versions", "Prompts"),
		func(ctx context.Context, in *diffIn) (*body[Diff], error) {
			from, err := d.Prompts.Version(ctx, in.From)
			if err != nil {
				return nil, fail(err)
			}
			to, err := d.Prompts.Version(ctx, in.To)
			if err != nil {
				return nil, fail(err)
			}
			if from.PromptID != in.ID || to.PromptID != in.ID {
				return nil, fail(apperr.New(apperr.CodeNotFound, "both versions must be of prompt %q", in.ID))
			}
			return &body[Diff]{Diff{From: in.From, To: in.To, Lines: prompts.Diff(from.Body, to.Body)}}, nil
		})
}

// --- secrets ---

type SecretPath struct {
	Name string `path:"name"`
}

// PutSecret writes a secret. The value is never read back.
type PutSecret struct {
	Description string  `json:"description,omitempty" maxLength:"500"`
	Value       *string `json:"value,omitempty" doc:"The value: required to create, a rotation to change; omit to keep it" maxLength:"65536"`
}

func registerSecrets(a huma.API, d *Deps) {
	huma.Register(a, op("list-secrets", http.MethodGet, "/secrets", "Every secret, without values", "Secrets"),
		func(ctx context.Context, _ *struct{}) (*body[list[secrets.Secret]], error) {
			ss := []secrets.Secret{}
			if d.Secrets != nil {
				stored, err := d.Secrets.List(ctx)
				if err != nil {
					return nil, fail(err)
				}
				ss = append(ss, stored...)
			}
			// A file whose name is stored too is shadowed: the stored value wins.
			for _, name := range d.SecretFiles.Names() {
				if !slices.ContainsFunc(ss, func(s secrets.Secret) bool { return s.Name == name }) {
					ss = append(ss, secrets.Secret{Name: name, Source: "file", Description: "from the secrets folder"})
				}
			}
			slices.SortFunc(ss, func(a, b secrets.Secret) int { return strings.Compare(a.Name, b.Name) })
			return &body[list[secrets.Secret]]{list[secrets.Secret]{Items: ss}}, nil
		})
	type putIn struct {
		SecretPath
		IfMatchHeader
		Body PutSecret
	}
	huma.Register(a, op("put-secret", http.MethodPut, "/secrets/{name}", "Create a secret (without If-Match) or change it (with it)", "Secrets"),
		func(ctx context.Context, in *putIn) (*tagged[secrets.Secret], error) {
			if d.Secrets == nil {
				return nil, fail(errNoSecrets)
			}
			rev, err := revision(in.IfMatch)
			if err != nil {
				return nil, err
			}
			s, err := d.Secrets.Put(ctx, Actor(ctx), secrets.Put{Name: in.Name, Description: in.Body.Description, Value: in.Body.Value, IfMatch: rev})
			if err != nil {
				return nil, fail(err)
			}
			return &tagged[secrets.Secret]{etag(s.Revision), s}, nil
		})
	type delIn struct {
		SecretPath
		IfMatchHeader
	}
	huma.Register(a, op("delete-secret", http.MethodDelete, "/secrets/{name}", "Delete a secret", "Secrets"),
		func(ctx context.Context, in *delIn) (*struct{}, error) {
			if d.Secrets == nil {
				return nil, fail(errNoSecrets)
			}
			rev, err := requireRevision(in.IfMatch)
			if err != nil {
				return nil, err
			}
			return nil, fail(d.Secrets.Delete(ctx, in.Name, rev))
		})
}

// --- conversations ---

// ConversationDetail is a conversation with its items and feedback.
type ConversationDetail struct {
	conversation.Conversation
	Items []trace.Item `json:"items"`
	// More is set when the conversation has more items than were returned.
	More     bool                `json:"more"`
	Feedback []feedback.Feedback `json:"feedback_items"`
	// Sessions are the front.session items the conversation's Front turns
	// ran in, with the system prompt: a session spans many conversations,
	// so they are not among its items.
	Sessions []trace.Item `json:"sessions"`
}

const maxItems = 2000

func registerConversations(a huma.API, d *Deps) {
	type listIn struct {
		Operator     string `query:"operator"`
		Source       string `query:"source"`
		Origin       string `query:"origin" enum:"operator,call,brain,event,api,"`
		State        string `query:"state" enum:"open,ended,"`
		Problems     bool   `query:"problems" doc:"Only conversations with problems"`
		WithFeedback bool   `query:"feedback" doc:"Only conversations with open feedback"`
		Playground   string `query:"playground" enum:"true,false," doc:"Only playground conversations (true) or real ones (false)"`
		Before       string `query:"before" doc:"next_before of the previous page"`
		Limit        int    `query:"limit" minimum:"1" maximum:"200" default:"50"`
	}
	huma.Register(a, op("list-conversations", http.MethodGet, "/conversations", "Conversations, newest first", "Conversations"),
		func(ctx context.Context, in *listIn) (*body[list[conversation.Conversation]], error) {
			q := conversation.Query{Operator: in.Operator, Source: in.Source, Origin: in.Origin, Problems: in.Problems,
				WithFeedback: in.WithFeedback, Before: in.Before, Limit: in.Limit}
			if in.State != "" {
				open := in.State == "open"
				q.Open = &open
			}
			if in.Playground != "" {
				pg := in.Playground == "true"
				q.Playground = &pg
			}
			acc, err := d.access(ctx)
			if err != nil {
				return nil, err
			}
			q.Operators = only(acc)
			cs, err := conversation.List(ctx, d.DB, q)
			if err != nil {
				return nil, fail(err)
			}
			out := list[conversation.Conversation]{Items: cs}
			if len(cs) == q.Limit && q.Limit > 0 {
				out.NextBefore = cs[len(cs)-1].ID
			}
			return &body[list[conversation.Conversation]]{out}, nil
		})
	type getIn struct {
		ID    string `path:"id"`
		After string `query:"after" doc:"Only the items after this item id (a live view's next poll)"`
	}
	huma.Register(a, op("get-conversation", http.MethodGet, "/conversations/{id}", "A conversation with its items and feedback", "Conversations"),
		func(ctx context.Context, in *getIn) (*body[ConversationDetail], error) {
			c, err := d.seeConversation(ctx, in.ID)
			if err != nil {
				return nil, err
			}
			items, err := trace.List(ctx, d.DB, trace.Query{Conversation: c.ID, After: in.After, Limit: maxItems + 1})
			if err != nil {
				return nil, fail(err)
			}
			out := ConversationDetail{Conversation: c, Items: items}
			if len(items) > maxItems {
				out.Items, out.More = items[:maxItems], true
			}
			if out.Items == nil {
				out.Items = []trace.Item{}
			}
			var spans []string
			seen := map[string]bool{}
			for _, it := range out.Items {
				if it.Type == "front.turn" && it.Parent != "" && !seen[it.Parent] {
					seen[it.Parent] = true
					spans = append(spans, it.Parent)
				}
			}
			if out.Sessions, err = trace.Spans(ctx, d.DB, spans, "front.session"); err != nil {
				return nil, fail(err)
			}
			if out.Sessions == nil {
				out.Sessions = []trace.Item{}
			}
			if out.Feedback, err = d.Feedback.List(ctx, feedback.Query{Conversation: c.ID, Limit: 500}); err != nil {
				return nil, fail(err)
			}
			return &body[ConversationDetail]{out}, nil
		})
}

// --- feedback ---

// Thread is a comment with its replies.
type Thread struct {
	feedback.Feedback
	Replies []feedback.Feedback `json:"replies"`
}

func registerFeedback(a huma.API, d *Deps) {
	type listIn struct {
		Conversation string `query:"conversation"`
		State        string `query:"state" enum:"open,acknowledged,resolved,wont_fix,unresolved,"`
		Before       string `query:"before"`
		Limit        int    `query:"limit" minimum:"1" maximum:"200" default:"50"`
	}
	huma.Register(a, op("list-feedback", http.MethodGet, "/feedback", "Comments with their replies, newest first", "Feedback"),
		func(ctx context.Context, in *listIn) (*body[list[Thread]], error) {
			q := feedback.Query{Conversation: in.Conversation, State: in.State, Before: in.Before, Limit: in.Limit}
			if in.State == "unresolved" {
				q.State, q.Unresolved = "", true
			}
			acc, err := d.access(ctx)
			if err != nil {
				return nil, err
			}
			q.Operators = only(acc)
			fs, err := d.Feedback.List(ctx, q)
			if err != nil {
				return nil, fail(err)
			}
			out := list[Thread]{Items: make([]Thread, 0, len(fs))}
			for _, f := range fs {
				rs, err := d.Feedback.Replies(ctx, f.ID)
				if err != nil {
					return nil, fail(err)
				}
				out.Items = append(out.Items, Thread{f, rs})
			}
			if len(fs) == in.Limit {
				out.NextBefore = fs[len(fs)-1].ID
			}
			return &body[list[Thread]]{out}, nil
		})
	huma.Register(a, op("add-feedback", http.MethodPost, "/feedback", "Comment on a conversation or one of its items, or reply to a comment", "Feedback"),
		func(ctx context.Context, in *body[feedback.New]) (*tagged[feedback.Feedback], error) {
			if _, err := d.seeConversation(ctx, in.Body.Conversation); err != nil {
				return nil, err
			}
			f, err := d.Feedback.Add(ctx, Actor(ctx), in.Body)
			if err != nil {
				return nil, fail(err)
			}
			return &tagged[feedback.Feedback]{etag(f.Revision), f}, nil
		})
	type patchIn struct {
		ID string `path:"id"`
		IfMatchHeader
		Body feedback.Change
	}
	huma.Register(a, op("update-feedback", http.MethodPatch, "/feedback/{id}", "Move a comment's state, or change its resolution or labels", "Feedback"),
		func(ctx context.Context, in *patchIn) (*tagged[feedback.Feedback], error) {
			rev, err := requireRevision(in.IfMatch)
			if err != nil {
				return nil, err
			}
			cur, err := d.Feedback.Get(ctx, in.ID)
			if err != nil {
				return nil, fail(err)
			}
			if _, err := d.seeConversation(ctx, cur.Conversation); err != nil {
				return nil, fail(errNotYours("feedback", in.ID))
			}
			f, err := d.Feedback.Update(ctx, in.ID, rev, in.Body)
			if err != nil {
				return nil, fail(err)
			}
			return &tagged[feedback.Feedback]{etag(f.Revision), f}, nil
		})
}
