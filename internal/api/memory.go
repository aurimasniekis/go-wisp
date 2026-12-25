package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/llm/core"
	"github.com/aurimasniekis/go-x/llm/dreamer"
	xmem "github.com/aurimasniekis/go-x/llm/memory"
	"github.com/danielgtaylor/huma/v2"

	"github.com/aurimasniekis/go-wisp/internal/memory"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/setup"
)

// MemoryNote is one note of an operator's memory, without its body.
type MemoryNote struct {
	Path        string     `json:"path"`
	Name        string     `json:"name"`
	Description string     `json:"description,omitempty"`
	Type        string     `json:"type,omitempty"`
	Tags        []string   `json:"tags,omitempty"`
	Pinned      bool       `json:"pinned,omitempty" doc:"Written by the operator: shown whole to the models, never changed by a dream"`
	Expires     *time.Time `json:"expires,omitempty"`
}

// MemoryProblem is something wrong with a note.
type MemoryProblem struct {
	Path   string `json:"path"`
	Kind   string `json:"kind" doc:"invalid, duplicate-name, no-description or dangling-link"`
	Detail string `json:"detail,omitempty"`
}

// MemoryView is an operator's memory: its notes and its dreams' state.
type MemoryView struct {
	Operator string          `json:"operator"`
	Enabled  bool            `json:"enabled" doc:"Whether the memory settings turn memory on"`
	Revision string          `json:"revision,omitempty" doc:"The current revision; empty for a memory with nothing in it yet"`
	Notes    []MemoryNote    `json:"notes"`
	Problems []MemoryProblem `json:"problems"`
	Dreaming bool            `json:"dreaming" doc:"A dream is running now"`
	// Open is the dream waiting for review, if any: no other dream runs
	// until it is accepted or rejected.
	Open      string     `json:"open,omitempty"`
	LastDream *time.Time `json:"last_dream,omitempty"`
}

// MemoryNoteText is one note's file.
type MemoryNoteText struct {
	Path     string `json:"path"`
	Text     string `json:"text"`
	Revision string `json:"revision" doc:"The revision it was read at: pass it as base when saving"`
}

// MemoryRevision is one entry of a memory's history.
type MemoryRevision struct {
	Revision string           `json:"revision"`
	Parent   string           `json:"parent,omitempty"`
	Author   string           `json:"author,omitempty"`
	Reason   string           `json:"reason,omitempty"`
	At       time.Time        `json:"at"`
	Changes  []MemoryFileDiff `json:"changes"`
}

// MemoryFileDiff is one file a revision changed, with both versions.
type MemoryFileDiff struct {
	Path   string `json:"path"`
	Op     string `json:"op" doc:"add, modify or delete"`
	Before string `json:"before,omitempty"`
	After  string `json:"after,omitempty"`
}

// MemoryRef is a citation: an item of a conversation (its id), a note
// (memory:path), a reviewer's feedback or a revision.
type MemoryRef struct {
	ID    string `json:"id"`
	Quote string `json:"quote,omitempty"`
}

// MemoryOp is one change a dream proposed.
type MemoryOp struct {
	Kind     string      `json:"kind" doc:"create, update, delete, move, merge or flag"`
	Path     string      `json:"path"`
	From     []string    `json:"from,omitempty"`
	Content  string      `json:"content,omitempty"`
	Flag     string      `json:"flag,omitempty"`
	Reason   string      `json:"reason,omitempty"`
	Evidence []MemoryRef `json:"evidence,omitempty"`
}

// MemoryRejection is an op the guardrails refused.
type MemoryRejection struct {
	Op     MemoryOp `json:"op"`
	Reason string   `json:"reason"`
}

// MemoryFinding is something a dream reports instead of acting on.
type MemoryFinding struct {
	Kind     string      `json:"kind" doc:"contradiction, instruction_conflict, stale, insight or question"`
	Text     string      `json:"text"`
	Evidence []MemoryRef `json:"evidence,omitempty"`
}

// MemoryEvidence is what a dream learned from.
type MemoryEvidence struct {
	ID           string    `json:"id"`
	Kind         string    `json:"kind,omitempty"`
	At           time.Time `json:"at,omitzero"`
	Text         string    `json:"text"`
	Conversation string    `json:"conversation,omitempty"`
}

// MemoryFeedback is a reviewer's word on a dream.
type MemoryFeedback struct {
	ID      string    `json:"id"`
	Verdict string    `json:"verdict"`
	Author  string    `json:"author,omitempty"`
	Text    string    `json:"text,omitempty"`
	Ops     []int     `json:"ops,omitempty"`
	At      time.Time `json:"at"`
}

// MemoryDream is one dream: what it proposed and what became of it.
type MemoryDream struct {
	ID       string     `json:"id"`
	Created  time.Time  `json:"created"`
	Status   string     `json:"status" doc:"open, merging, merged, rejected, superseded, no_change or refused (the guardrails refused every change)"`
	Summary  string     `json:"summary,omitempty"`
	Ops      int        `json:"ops" doc:"Changes that passed the guardrails"`
	Rejected int        `json:"rejected" doc:"Changes the guardrails refused"`
	Findings int        `json:"findings"`
	Evidence int        `json:"evidence"`
	CostUSD  float64    `json:"cost_usd"`
	Revision string     `json:"revision,omitempty" doc:"The revision its merge made"`
	Decided  *time.Time `json:"decided,omitempty"`
}

// MemoryDreamDetail is one dream in full.
type MemoryDreamDetail struct {
	MemoryDream
	Base      string            `json:"base,omitempty"`
	Accepted  []MemoryOp        `json:"accepted"`
	Refused   []MemoryRejection `json:"refused"`
	Found     []MemoryFinding   `json:"found"`
	Learned   []MemoryEvidence  `json:"learned"`
	Feedback  []MemoryFeedback  `json:"feedback"`
	MergeNote []string          `json:"merge_notes,omitempty"`
}

func registerMemory(a huma.API, d *Deps) {
	tag := "Memory"
	type opIn struct {
		Operator string `path:"operator"`
	}
	huma.Register(a, op("get-memory", http.MethodGet, "/memory/{operator}", "An operator's memory: its notes, their problems and its dreams' state", tag),
		func(ctx context.Context, in *opIn) (*body[MemoryView], error) {
			c, set, err := d.memoryOf(ctx, in.Operator)
			if err != nil {
				return nil, err
			}
			v := MemoryView{Operator: in.Operator, Enabled: set.Enabled, Notes: []MemoryNote{}, Problems: []MemoryProblem{}, Dreaming: d.Memory.Dreaming(in.Operator)}
			rev, err := c.Head(ctx)
			if err != nil && !errors.Is(err, xmem.ErrNotFound) {
				return nil, fail(err)
			}
			if rev != "" {
				ix, err := c.Index(ctx, rev)
				if err != nil {
					return nil, fail(err)
				}
				v.Revision = rev
				for _, n := range ix.Notes {
					mn := MemoryNote{Path: n.Path, Name: n.Name, Description: n.Description, Type: n.Type, Tags: n.Tags, Pinned: n.Pinned}
					if !n.Expires.IsZero() {
						mn.Expires = &n.Expires
					}
					v.Notes = append(v.Notes, mn)
				}
				for _, p := range ix.Problems {
					v.Problems = append(v.Problems, MemoryProblem{Path: p.Path, Kind: p.Kind, Detail: p.Detail})
				}
			}
			dr, err := d.Memory.Dreamer(in.Operator, set)
			if err != nil {
				return nil, fail(err)
			}
			ps, err := dr.Proposals(ctx, c.Scope())
			if err != nil {
				return nil, fail(err)
			}
			for _, p := range ps {
				if p.Status == dreamer.StatusOpen {
					v.Open = p.ID
				}
				if v.LastDream == nil || p.Created.After(*v.LastDream) {
					at := p.Created
					v.LastDream = &at
				}
			}
			return &body[MemoryView]{v}, nil
		})

	type noteIn struct {
		Operator string `path:"operator"`
		Path     string `query:"path" required:"true" doc:"The note's path, such as people/ona.md"`
		Revision string `query:"revision" doc:"A past revision; the current one when empty"`
	}
	huma.Register(a, op("get-memory-note", http.MethodGet, "/memory/{operator}/note", "One note's file", tag),
		func(ctx context.Context, in *noteIn) (*body[MemoryNoteText], error) {
			c, _, err := d.memoryOf(ctx, in.Operator)
			if err != nil {
				return nil, err
			}
			rev := in.Revision
			if rev == "" {
				if rev, err = c.Head(ctx); err != nil {
					return nil, fail(notFound(err, "note", in.Path))
				}
			}
			b, err := c.ReadFile(ctx, rev, in.Path)
			if err != nil {
				return nil, fail(notFound(err, "note", in.Path))
			}
			return &body[MemoryNoteText]{MemoryNoteText{Path: in.Path, Text: string(b), Revision: rev}}, nil
		})

	type saveIn struct {
		Operator string `path:"operator"`
		Body     struct {
			Path   string `json:"path" doc:"The note's path, such as people/ona.md"`
			Text   string `json:"text,omitempty" doc:"The whole file: frontmatter and body"`
			Base   string `json:"base,omitempty" doc:"The revision it was read at: when the note changed since, nothing is written and the answer is 412. Empty: whatever the note holds now is replaced"`
			Create bool   `json:"create,omitempty" doc:"Only write a new note: when the path already holds another text, nothing is written and the answer is 412. Not with base or delete"`
			Delete bool   `json:"delete,omitempty" doc:"Delete the note instead"`
		}
	}
	huma.Register(a, op("save-memory-note", http.MethodPost, "/memory/{operator}/note", "Write or delete one note", tag),
		func(ctx context.Context, in *saveIn) (*body[MemoryRevision], error) {
			c, _, err := d.memoryOf(ctx, in.Operator)
			if err != nil {
				return nil, err
			}
			if in.Body.Create && (in.Body.Delete || in.Body.Base != "") {
				return nil, fail(apperr.New(apperr.CodeInvalid, "create doesn't go with base or delete"))
			}
			ch := xmem.Change{Op: xmem.OpPut, Path: in.Body.Path, Data: []byte(in.Body.Text)}
			if in.Body.Create {
				ch.Base = xmem.Absent
			}
			reason := "edited in the console"
			if in.Body.Delete {
				ch, reason = xmem.Change{Op: xmem.OpDelete, Path: in.Body.Path}, "deleted in the console"
			} else if _, err := xmem.ParseNote(in.Body.Path, ch.Data); err != nil {
				return nil, fail(apperr.New(apperr.CodeInvalid, "%v", err))
			}
			base := in.Body.Base
			if base == "" {
				if base, err = c.Head(ctx); err != nil && !errors.Is(err, xmem.ErrNotFound) {
					return nil, fail(err)
				}
			}
			res, err := d.Memory.Store().Commit(ctx, c.Scope(), base, []xmem.Change{ch}, xmem.Meta{Author: Actor(ctx), Reason: reason})
			if in.Body.Create && errors.Is(err, xmem.ErrConflict) {
				return nil, fail(apperr.New(apperr.CodePrecondition, "there is already a note %s", in.Body.Path))
			}
			if err != nil {
				return nil, fail(memoryErr(err))
			}
			return d.memoryRevision(ctx, c, res.Revision)
		})

	type logIn struct {
		Operator string `path:"operator"`
		Path     string `query:"path" doc:"Only revisions that changed this note"`
		Limit    int    `query:"limit" minimum:"1" maximum:"200" default:"50"`
	}
	huma.Register(a, op("memory-log", http.MethodGet, "/memory/{operator}/log", "The memory's history, newest first, with what each revision changed", tag),
		func(ctx context.Context, in *logIn) (*body[list[MemoryRevision]], error) {
			c, _, err := d.memoryOf(ctx, in.Operator)
			if err != nil {
				return nil, err
			}
			revs, err := c.Log(ctx, in.Path, in.Limit)
			if errors.Is(err, xmem.ErrNotFound) {
				revs, err = nil, nil
			}
			if err != nil {
				return nil, fail(err)
			}
			out := list[MemoryRevision]{Items: []MemoryRevision{}}
			for _, r := range revs {
				mr, err := memoryRevisionOf(ctx, c, r)
				if err != nil {
					return nil, fail(err)
				}
				out.Items = append(out.Items, mr)
			}
			return &body[list[MemoryRevision]]{out}, nil
		})

	type undoIn struct {
		Operator string `path:"operator"`
		Body     struct {
			Revision string `json:"revision" doc:"The revision whose changes to undo"`
		}
	}
	huma.Register(a, op("undo-memory-revision", http.MethodPost, "/memory/{operator}/undo",
		"Undo one revision: its files go back to what they were before it, in a new revision on top", tag),
		func(ctx context.Context, in *undoIn) (*body[MemoryRevision], error) {
			c, _, err := d.memoryOf(ctx, in.Operator)
			if err != nil {
				return nil, err
			}
			r, err := c.Revision(ctx, in.Body.Revision)
			if err != nil {
				return nil, fail(notFound(err, "revision", in.Body.Revision))
			}
			diffs, err := c.Diff(ctx, r.Parent, r.Hash)
			if err != nil {
				return nil, fail(err)
			}
			head, err := c.Head(ctx)
			if err != nil {
				return nil, fail(err)
			}
			var changes []xmem.Change
			for _, df := range diffs {
				if df.Op == "add" {
					changes = append(changes, xmem.Change{Op: xmem.OpDelete, Path: df.Path, Base: df.To})
					continue
				}
				b, err := c.ReadFile(ctx, r.Parent, df.Path)
				if err != nil {
					return nil, fail(err)
				}
				changes = append(changes, xmem.Change{Op: xmem.OpPut, Path: df.Path, Data: b, Base: cmpBase(df.To)})
			}
			if len(changes) == 0 {
				return nil, fail(apperr.New(apperr.CodeInvalid, "revision %s changed nothing", in.Body.Revision))
			}
			res, err := d.Memory.Store().Commit(ctx, c.Scope(), head, changes,
				xmem.Meta{Author: Actor(ctx), Reason: "undid " + short(in.Body.Revision) + " in the console"})
			if err != nil {
				return nil, fail(memoryErr(err))
			}
			return d.memoryRevision(ctx, c, res.Revision)
		})

	huma.Register(a, op("memory-dreams", http.MethodGet, "/memory/{operator}/dreams", "The memory's dreams, newest first", tag),
		func(ctx context.Context, in *opIn) (*body[list[MemoryDream]], error) {
			c, set, err := d.memoryOf(ctx, in.Operator)
			if err != nil {
				return nil, err
			}
			dr, err := d.Memory.Dreamer(in.Operator, set)
			if err != nil {
				return nil, fail(err)
			}
			ps, err := dr.Proposals(ctx, c.Scope())
			if err != nil {
				return nil, fail(err)
			}
			out := list[MemoryDream]{Items: []MemoryDream{}}
			for _, p := range ps {
				out.Items = append(out.Items, dreamOf(p))
			}
			slices.SortFunc(out.Items, func(a, b MemoryDream) int { return b.Created.Compare(a.Created) })
			return &body[list[MemoryDream]]{out}, nil
		})

	type dreamIn struct {
		Operator string `path:"operator"`
		ID       string `path:"id"`
	}
	huma.Register(a, op("memory-dream", http.MethodGet, "/memory/{operator}/dreams/{id}",
		"One dream in full: the changes it proposed with their citations, the refused ones, its findings, what it learned from and its review", tag),
		func(ctx context.Context, in *dreamIn) (*body[MemoryDreamDetail], error) {
			c, set, err := d.memoryOf(ctx, in.Operator)
			if err != nil {
				return nil, err
			}
			dr, err := d.Memory.Dreamer(in.Operator, set)
			if err != nil {
				return nil, fail(err)
			}
			p, err := dr.Proposal(ctx, c.Scope(), in.ID)
			if err != nil {
				return nil, fail(notFound(err, "dream", in.ID))
			}
			return &body[MemoryDreamDetail]{dreamDetail(p)}, nil
		})

	type reviewIn struct {
		Operator string `path:"operator"`
		ID       string `path:"id"`
		Verdict  string `path:"verdict" enum:"accept,reject,comment"`
		Body     struct {
			Text string `json:"text,omitempty" doc:"What the reviewer says: later dreams read it"`
			Ops  []int  `json:"ops,omitempty" doc:"Accept: only these changes (indexes into accepted); all when empty"`
		}
	}
	huma.Register(a, op("review-memory-dream", http.MethodPost, "/memory/{operator}/dreams/{id}/{verdict}",
		"Accept (merge), reject or comment on a dream that waits for review", tag),
		func(ctx context.Context, in *reviewIn) (*body[MemoryDreamDetail], error) {
			c, set, err := d.memoryOf(ctx, in.Operator)
			if err != nil {
				return nil, err
			}
			dr, err := d.Memory.Dreamer(in.Operator, set)
			if err != nil {
				return nil, fail(err)
			}
			f := dreamer.Feedback{Author: Actor(ctx), Text: in.Body.Text, Ops: in.Body.Ops}
			var p *dreamer.Proposal
			switch in.Verdict {
			case "accept":
				p, err = dr.Accept(ctx, c.Scope(), in.ID, f)
			case "reject":
				p, err = dr.Reject(ctx, c.Scope(), in.ID, f)
			default:
				p, err = dr.Comment(ctx, c.Scope(), in.ID, f)
			}
			if err != nil {
				return nil, fail(memoryErr(notFound(err, "dream", in.ID)))
			}
			return &body[MemoryDreamDetail]{dreamDetail(p)}, nil
		})

	type dreamNowOut struct {
		Started bool `json:"started"`
	}
	huma.Register(a, op("start-memory-dream", http.MethodPost, "/memory/{operator}/dream",
		"Start a dream now, in the background: it learns from what was said since the last one", tag),
		func(ctx context.Context, in *opIn) (*body[dreamNowOut], error) {
			_, set, err := d.memoryOf(ctx, in.Operator)
			if err != nil {
				return nil, err
			}
			if d.Memory.Dreaming(in.Operator) {
				return nil, fail(apperr.New(apperr.CodeConflict, "a dream is already running"))
			}
			go func() {
				if _, err := d.Memory.Dream(context.WithoutCancel(ctx), in.Operator, set); err != nil && !errors.Is(err, memory.ErrBusy) {
					d.log().Warn("memory: the dream failed", "operator", in.Operator, "err", err)
				}
			}()
			return &body[dreamNowOut]{dreamNowOut{Started: true}}, nil
		})
}

// memoryOf returns an operator's collection and the memory settings, for a
// caller who may see the operator.
func (d *Deps) memoryOf(ctx context.Context, operator string) (*xmem.Collection, memory.Settings, error) {
	if d.Memory == nil {
		return nil, memory.Settings{}, fail(apperr.New(apperr.CodeUnavailable, "memory is not set up"))
	}
	acc, err := d.access(ctx)
	if err != nil {
		return nil, memory.Settings{}, err
	}
	if !acc.Sees(operator) {
		return nil, memory.Settings{}, fail(errNotYours("operator", operator))
	}
	s, err := setup.FromResources(ctx, d.DB.Read())
	if err != nil {
		return nil, memory.Settings{}, fail(err)
	}
	if !slices.ContainsFunc(s.Operators, func(o persona.Operator) bool { return o.ID == operator }) {
		return nil, memory.Settings{}, fail(errNotYours("operator", operator))
	}
	c, err := d.Memory.Collection(operator)
	if err != nil {
		return nil, memory.Settings{}, fail(apperr.New(apperr.CodeInvalid, "%v", err))
	}
	return c, s.Memory, nil
}

func (d *Deps) memoryRevision(ctx context.Context, c *xmem.Collection, rev string) (*body[MemoryRevision], error) {
	r, err := c.Revision(ctx, rev)
	if err != nil {
		return nil, fail(err)
	}
	mr, err := memoryRevisionOf(ctx, c, *r)
	if err != nil {
		return nil, fail(err)
	}
	return &body[MemoryRevision]{mr}, nil
}

func memoryRevisionOf(ctx context.Context, c *xmem.Collection, r xmem.Revision) (MemoryRevision, error) {
	mr := MemoryRevision{Revision: r.Hash, Parent: r.Parent, Author: r.Author, Reason: r.Reason, At: r.At, Changes: []MemoryFileDiff{}}
	diffs, err := c.Diff(ctx, r.Parent, r.Hash)
	if err != nil {
		return mr, err
	}
	for _, df := range diffs {
		fd := MemoryFileDiff{Path: df.Path, Op: df.Op}
		if df.From != "" {
			b, err := c.ReadFile(ctx, r.Parent, df.Path)
			if err != nil {
				return mr, err
			}
			fd.Before = string(b)
		}
		if df.To != "" {
			b, err := c.ReadFile(ctx, r.Hash, df.Path)
			if err != nil {
				return mr, err
			}
			fd.After = string(b)
		}
		mr.Changes = append(mr.Changes, fd)
	}
	return mr, nil
}

// cmpBase is the Base of a change made from content with hash h.
func cmpBase(h string) string {
	if h == "" {
		return xmem.Absent
	}
	return h
}

func short(rev string) string {
	if len(rev) > 8 {
		return rev[:8]
	}
	return rev
}

func usd(c core.Cost) float64 { return float64(c.Amount) / float64(core.CostUnit) }

func dreamOf(p *dreamer.Proposal) MemoryDream {
	md := MemoryDream{ID: p.ID, Created: p.Created, Status: string(p.Status), Summary: p.Report.Summary, Ops: len(p.Accepted),
		Rejected: len(p.Rejected) + p.RejectedOmitted, Findings: len(p.Report.Findings), Evidence: len(p.Evidence),
		CostUSD: usd(p.Spend.Cost), Revision: p.Revision}
	if !p.Decided.IsZero() {
		at := p.Decided
		md.Decided = &at
	}
	return md
}

func refs(rs []dreamer.Ref) []MemoryRef {
	out := make([]MemoryRef, 0, len(rs))
	for _, r := range rs {
		out = append(out, MemoryRef{ID: r.ID, Quote: r.Quote})
	}
	return out
}

func memoryOp(o dreamer.Op) MemoryOp {
	return MemoryOp{Kind: string(o.Kind), Path: o.Path, From: o.From, Content: o.Content, Flag: o.Flag, Reason: o.Reason, Evidence: refs(o.Evidence)}
}

func dreamDetail(p *dreamer.Proposal) MemoryDreamDetail {
	dd := MemoryDreamDetail{MemoryDream: dreamOf(p), Base: p.Base, Accepted: []MemoryOp{}, Refused: []MemoryRejection{}, Found: []MemoryFinding{},
		Learned: []MemoryEvidence{}, Feedback: []MemoryFeedback{}, MergeNote: p.MergeNotes}
	for _, o := range p.Accepted {
		dd.Accepted = append(dd.Accepted, memoryOp(o))
	}
	for _, r := range p.Rejected {
		dd.Refused = append(dd.Refused, MemoryRejection{Op: memoryOp(r.Op), Reason: r.Reason})
	}
	for _, f := range p.Report.Findings {
		dd.Found = append(dd.Found, MemoryFinding{Kind: string(f.Kind), Text: f.Text, Evidence: refs(f.Evidence)})
	}
	for _, e := range p.Evidence {
		dd.Learned = append(dd.Learned, MemoryEvidence{ID: e.ID, Kind: e.Kind, At: e.At, Text: e.Text, Conversation: e.Meta["conversation"]})
	}
	for _, f := range p.Feedback {
		dd.Feedback = append(dd.Feedback, MemoryFeedback{ID: f.ID, Verdict: string(f.Verdict), Author: f.Author, Text: f.Text, Ops: f.Ops, At: f.At})
	}
	return dd
}

// notFound turns a store's not-found into the API's.
func notFound(err error, what, id string) error {
	if errors.Is(err, xmem.ErrNotFound) || errors.Is(err, dreamer.ErrNotFound) {
		return apperr.New(apperr.CodeNotFound, "%s %q not found", what, id)
	}
	return err
}

// memoryErr turns the memory's errors into the API's.
func memoryErr(err error) error {
	var ae *apperr.Error
	switch {
	case errors.As(err, &ae):
		return err
	case errors.Is(err, xmem.ErrSecret):
		return apperr.New(apperr.CodeInvalid, "the note holds what looks like a secret: memory never keeps secrets")
	case errors.Is(err, xmem.ErrForbiddenPath), errors.Is(err, xmem.ErrTooLarge), errors.Is(err, xmem.ErrInvalidNote), errors.Is(err, xmem.ErrInvalidContent):
		return apperr.New(apperr.CodeInvalid, "%v", err)
	case errors.Is(err, dreamer.ErrStale): // before ErrConflict, which it wraps
		return apperr.New(apperr.CodeConflict, "the notes changed since this dream; reject it and dream again")
	case errors.Is(err, xmem.ErrConflict):
		what := "the note"
		var ce *xmem.ConflictError
		if errors.As(err, &ce) && len(ce.Conflicts) > 0 {
			paths := make([]string, len(ce.Conflicts))
			for i, c := range ce.Conflicts {
				paths[i] = c.Path
			}
			what = strings.Join(paths, ", ")
		}
		return apperr.New(apperr.CodePrecondition, "%s changed in the meantime", what)
	case errors.Is(err, dreamer.ErrDreamOpen), errors.Is(err, dreamer.ErrDecided), errors.Is(err, dreamer.ErrBusy), errors.Is(err, memory.ErrBusy):
		return apperr.New(apperr.CodeConflict, "%v", err)
	}
	return err
}

func (d *Deps) log() *slog.Logger {
	if d.Log != nil {
		return d.Log
	}
	return slog.Default()
}
