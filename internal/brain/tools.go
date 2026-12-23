package brain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

// schemas keeps the tools' input schemas: every session's server is built
// anew, and reflecting on them is most of that.
var schemas = mcp.NewSchemaCache()

// server returns the "brain" MCP server bound to one session.
func (s *Supervisor) server(ss *session) *mcp.Server {
	srv := mcp.NewServer(&mcp.Implementation{Name: "brain", Version: "v0.1.0"}, &mcp.ServerOptions{SchemaCache: schemas})
	t := &tools{s: s, ss: ss}
	add(srv, "note", "Tell the operator something, through their assistant, who says it in their own words. kind: tell (news or a result), call (time-critical: ring them now), hold (keep it until they are free). Most event and state wakes need no note.", t.note)
	add(srv, "ask", "Ask the operator one short question they can answer by voice. Only for a fact you cannot find or infer, never for permission, except a worker's request: name it in permissions. Give a default when there is a sensible one: if nobody answers in time you are woken to go with it. Then end your turn: the answer wakes you on this thread.", t.ask)
	add(srv, "subscribe", "Wake this session when a Pulse event matches subject (a NATS pattern such as evt.backup.*.failed or evt.home.>) and filter (data key=value pairs). repeat=false (the default) wakes once, then drops the subscription.", t.subscribe)
	add(srv, "watch_state", "Wake this session when a Pulse state changes to match the condition. repeat=false (the default) wakes once.", t.watch)
	add(srv, "wake_at", "Wake this session later: at a local time (2006-01-02 15:04), in_minutes, or on a cron schedule (5 fields, repeating). The note says what to do then. It wakes you, not the operator.", t.wakeAt)
	add(srv, "cancel", "Cancel one of this session's subscriptions, watches or timers by id.", t.cancel)
	add(srv, "list_mine", "This session's subscriptions, watches, timers and open question.", t.listMine)
	add(srv, "finish", "End this session: its subscriptions and timers stop. Call it when the job is done and nothing is left to wait for, after telling the operator the result. outcome: done, or failed when the job wasn't done (after stuck).", t.finish)
	add(srv, "stuck", "Get advice when something failed and you are about to tell the operator you couldn't do the job: a stronger model reads the request, this session's record and your tools, and says what to do instead. Call it before telling the operator; notes of this turn not sent yet are withdrawn. It takes a minute or two.", t.stuck)
	if s.cfg.Workers != nil {
		s.addWorkerTools(srv, t)
	}
	if s.cfg.Attachments != nil {
		s.addFileTools(srv, t)
	}
	if s.cfg.Memory != nil {
		s.addMemoryTools(srv, t)
	}
	return srv
}

// add registers a tool. An error becomes an error result the model reads
// (the SDK sets IsError).
func add[In any](srv *mcp.Server, name, desc string, fn func(context.Context, In) (any, error)) {
	mcp.AddTool(srv, &mcp.Tool{Name: name, Description: desc}, func(ctx context.Context, _ *mcp.CallToolRequest, in In) (*mcp.CallToolResult, any, error) {
		res, err := fn(ctx, in)
		if err != nil {
			return nil, nil, err
		}
		text, ok := res.(string)
		if !ok {
			b, err := json.Marshal(res)
			if err != nil {
				return nil, nil, err
			}
			text = string(b)
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}, nil, nil
	})
}

type tools struct {
	s  *Supervisor
	ss *session
}

// nextID returns a session-local hold id. s.mu is held.
func (t *tools) nextID(prefix string) string {
	t.ss.seq++
	return prefix + strconv.Itoa(t.ss.seq)
}

// refuse records a refused call and returns its error.
func (t *tools) refuse(tool string, err error) error {
	t.s.emit(t.ss, "brain.problem", map[string]any{"tool": tool, "refused": err.Error()})
	return err
}

type noteIn struct {
	Kind    string   `json:"kind" jsonschema:"tell, call or hold"`
	Urgency string   `json:"urgency,omitempty" jsonschema:"low, normal (default) or high"`
	Via     string   `json:"via,omitempty" jsonschema:"a hint: text, voice or call"`
	Text    string   `json:"text" jsonschema:"plain words for a person, by value: no ids, links or paths"`
	Content string   `json:"content,omitempty" jsonschema:"what the operator asked to get (a menu, a list, a draft, a quote), passed on whole: its names and wording in their original language"`
	Files   []string `json:"files,omitempty" jsonschema:"files to send with it (f-... ids: ones the operator sent, or from share_file), at most 10"`
}

func (t *tools) note(_ context.Context, in noteIn) (any, error) {
	switch in.Kind {
	case front.NoteTell, front.NoteCall, front.NoteHold:
	case front.NoteAsk:
		return nil, t.refuse("note", errors.New("use the ask tool to ask"))
	default:
		return nil, t.refuse("note", fmt.Errorf("kind %q: use tell, call or hold", in.Kind))
	}
	n, err := t.makeNote(in.Kind, in.Urgency, in.Via, in.Text)
	if err != nil {
		return nil, t.refuse("note", err)
	}
	n.Content = strings.TrimSpace(in.Content)
	if n.Files, err = t.noteFiles(in.Kind, in.Files); err != nil {
		return nil, t.refuse("note", err)
	}
	t.send(n)
	if len(n.Files) > 0 {
		return fmt.Sprintf("Noted for the operator, with %d file(s).", len(n.Files)), nil
	}
	return "Noted for the operator.", nil
}

func (t *tools) makeNote(kind, urgency, via, text string) (front.Note, error) {
	if urgency == "" {
		urgency = UrgencyNormal
	}
	if !slices.Contains([]string{UrgencyLow, UrgencyNormal, UrgencyHigh}, urgency) {
		return front.Note{}, fmt.Errorf("urgency %q: use low, normal or high", urgency)
	}
	if via != "" && !slices.Contains([]string{"text", "voice", "call"}, via) {
		return front.Note{}, fmt.Errorf("via %q: use text, voice or call", via)
	}
	if strings.TrimSpace(text) == "" {
		return front.Note{}, errors.New("empty text")
	}
	now := t.s.now()
	return front.Note{ID: trace.NewID(now), Thread: t.ss.thread, Kind: kind, Urgency: urgency, Via: via, Text: text, At: now}, nil
}

// send records a note and puts it in the session's outbox, which goes to
// the Front when the turn ends, so the Front sees what one turn says
// together. A question, a call or an urgent note goes at once, with what
// the outbox holds before it.
func (t *tools) send(n front.Note) {
	t.s.mu.Lock()
	t.ss.notes++
	if len(t.ss.outbox) == 0 {
		t.ss.unsaid.owed, t.ss.unsaid.turnOwes, t.ss.unsaid.informed = t.ss.owed, t.ss.turnOwes, t.ss.informed
	}
	t.ss.owed, t.ss.turnOwes = false, false
	t.ss.informed = t.ss.informed || n.Kind != front.NoteAsk
	t.s.emit(t.ss, "brain.note", n)
	t.ss.outbox = append(t.ss.outbox, n)
	now := n.Kind == front.NoteAsk || n.Kind == front.NoteCall || n.Urgency == UrgencyHigh
	t.s.mu.Unlock()
	if now {
		t.s.flush(t.ss)
	}
}

type askIn struct {
	Question    string `json:"question" jsonschema:"one short question a person can answer by voice"`
	Urgency     string `json:"urgency,omitempty" jsonschema:"low, normal (default) or high; it sets how long the question waits"`
	Default     string `json:"default,omitempty" jsonschema:"what you will do if nobody answers in time; leave empty for anything irreversible"`
	WaitMinutes int    `json:"wait_minutes,omitempty" jsonschema:"how long to wait, when the job has its own deadline; otherwise the urgency decides"`
	// Permissions are the workers' requests the question is about, as
	// "worker/request": the answer to it allows only these.
	Permissions []string `json:"permissions,omitempty" jsonschema:"when you ask about a worker's permission request: the requests this question is about, as worker/request (w-.../p...). The answer allows only the ones named here"`
	// Always is the operator's to give: only a question that says so asks for it.
	Always bool `json:"always,omitempty" jsonschema:"with permissions: your question says that a yes also allows this kind of call for the rest of the job. Without it a yes allows the requests once"`
}

func (t *tools) ask(_ context.Context, in askIn) (any, error) {
	n, err := t.makeNote(front.NoteAsk, in.Urgency, "", in.Question)
	if err != nil {
		return nil, t.refuse("ask", err)
	}
	if in.Always && len(in.Permissions) == 0 {
		return nil, t.refuse("ask", errors.New("always goes with permissions: name the requests"))
	}
	wait := t.s.cfg.AskWait[n.Urgency]
	if in.WaitMinutes < 0 {
		return nil, t.refuse("ask", errors.New("wait_minutes must be positive"))
	}
	if in.WaitMinutes > 0 {
		wait = time.Duration(in.WaitMinutes) * time.Minute
	}
	n.Default, n.Expires = strings.TrimSpace(in.Default), n.At.Add(wait)
	t.s.mu.Lock()
	if t.ss.finished {
		t.s.mu.Unlock()
		return nil, t.refuse("ask", errors.New("you finished this job, so nothing would wait for the answer: end your turn"))
	}
	if q := t.ss.question; q != nil {
		t.s.mu.Unlock()
		return nil, t.refuse("ask", fmt.Errorf("already waiting for an answer to %q", q.Text))
	}
	if err := t.s.asks(t.ss, in.Permissions); err != nil {
		t.s.mu.Unlock()
		return nil, t.refuse("ask", err)
	}
	t.ss.question = &Question{Text: n.Text, Urgency: n.Urgency, Default: n.Default, Asked: n.At, Expires: n.Expires, Note: n.ID, Permissions: in.Permissions, always: in.Always}
	others := ""
	if left := t.s.unasked(t.ss); len(left) > 0 {
		others = fmt.Sprintf(" The answer allows no request this question does not name: ask about %s once it is closed.", names(left))
	}
	t.s.mu.Unlock()
	t.send(n)
	t.s.wakeRun()
	by := n.Expires.In(t.s.cfg.Location).Format("Mon 15:04")
	if n.Default != "" {
		return fmt.Sprintf("Asked. End your turn now, with no other note: the answer wakes you on this thread. If nobody answers by %s, you are woken to go with your default (%s).%s", by, n.Default, others), nil
	}
	return fmt.Sprintf("Asked. End your turn now, with no other note: the answer wakes you on this thread. If nobody answers by %s, you are woken to drop what needed it.%s", by, others), nil
}

type subIn struct {
	Subject string `json:"subject" jsonschema:"NATS subject pattern, e.g. evt.backup.*.failed"`
	Filter  Filter `json:"filter,omitempty" jsonschema:"data fields that must match, as key: value"`
	Note    string `json:"note" jsonschema:"what to do when it fires"`
	Repeat  bool   `json:"repeat,omitempty" jsonschema:"keep waking on every match instead of once"`
}

func (t *tools) subscribe(_ context.Context, in subIn) (any, error) {
	if strings.TrimSpace(in.Subject) == "" {
		return nil, t.refuse("subscribe", errors.New("empty subject"))
	}
	t.s.mu.Lock()
	sub := Sub{ID: t.nextID("sub"), Subject: in.Subject, Filter: in.Filter, Note: in.Note, Once: !in.Repeat}
	t.ss.subs = append(t.ss.subs, sub)
	t.s.emit(t.ss, "brain.hold", map[string]any{"event": "added", "kind": HoldSub, "hold": sub})
	t.s.mu.Unlock()
	return sub, nil
}

type watchIn struct {
	Name      string `json:"name" jsonschema:"state name, e.g. home.away"`
	Condition string `json:"condition" jsonschema:"one of: changed, = value, != value"`
	Note      string `json:"note" jsonschema:"what to do when it fires"`
	Repeat    bool   `json:"repeat,omitempty" jsonschema:"keep waking on every match instead of once"`
}

func (t *tools) watch(_ context.Context, in watchIn) (any, error) {
	if in.Name == "" {
		return nil, t.refuse("watch_state", errors.New("empty state name"))
	}
	if err := checkCond(in.Condition); err != nil {
		return nil, t.refuse("watch_state", err)
	}
	t.s.mu.Lock()
	w := Watch{ID: t.nextID("watch"), Name: in.Name, Cond: in.Condition, Note: in.Note, Once: !in.Repeat}
	t.ss.watches = append(t.ss.watches, w)
	t.s.emit(t.ss, "brain.hold", map[string]any{"event": "added", "kind": HoldWatch, "hold": w})
	t.s.mu.Unlock()
	return w, nil
}

type wakeIn struct {
	At        string `json:"at,omitempty" jsonschema:"local time, 2006-01-02 15:04"`
	InMinutes int    `json:"in_minutes,omitempty"`
	Cron      string `json:"cron,omitempty" jsonschema:"5-field cron schedule in the operator's zone, repeating"`
	Note      string `json:"note" jsonschema:"what to do then"`
}

func (t *tools) wakeAt(_ context.Context, in wakeIn) (any, error) {
	now := t.s.now()
	set := 0
	var tm Timer
	if in.At != "" {
		set++
		at, err := parseLocal(in.At, t.s.cfg.Location)
		if err != nil {
			return nil, t.refuse("wake_at", err)
		}
		if !at.After(now) {
			return nil, t.refuse("wake_at", fmt.Errorf("%s is not in the future (now %s)", in.At, now.In(t.s.cfg.Location).Format("2006-01-02 15:04")))
		}
		tm.At = at
	}
	if in.InMinutes != 0 {
		set++
		if in.InMinutes < 0 {
			return nil, t.refuse("wake_at", errors.New("in_minutes must be positive"))
		}
		tm.At = now.Add(time.Duration(in.InMinutes) * time.Minute)
	}
	if in.Cron != "" {
		set++
		sc, err := t.s.schedule(in.Cron)
		if err != nil {
			return nil, t.refuse("wake_at", err)
		}
		tm.Cron, tm.At = in.Cron, sc.Next(now).UTC()
	}
	if set != 1 {
		return nil, t.refuse("wake_at", errors.New("give exactly one of at, in_minutes, cron"))
	}
	t.s.mu.Lock()
	tm.ID, tm.Note = t.nextID("timer"), in.Note
	t.ss.timers = append(t.ss.timers, tm)
	t.s.emit(t.ss, "brain.hold", map[string]any{"event": "added", "kind": HoldTimer, "hold": tm})
	t.s.mu.Unlock()
	t.s.wakeRun()
	return map[string]string{"id": tm.ID, "at": tm.At.In(t.s.cfg.Location).Format("Mon 2006-01-02 15:04")}, nil
}

func parseLocal(s string, loc *time.Location) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC(), nil
	}
	for _, f := range []string{"2006-01-02 15:04", "2006-01-02T15:04", "2006-01-02T15:04:05", "2006-01-02 15:04:05"} {
		if t, err := time.ParseInLocation(f, s, loc); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("time %q: use 2006-01-02 15:04", s)
}

type cancelIn struct {
	ID string `json:"id" jsonschema:"a subscription, watch or timer id"`
}

func (t *tools) cancel(_ context.Context, in cancelIn) (any, error) {
	t.s.mu.Lock()
	defer t.s.mu.Unlock()
	if i := slices.IndexFunc(t.ss.subs, func(x Sub) bool { return x.ID == in.ID }); i >= 0 {
		t.s.emit(t.ss, "brain.hold", map[string]any{"event": "cancelled", "kind": HoldSub, "hold": t.ss.subs[i]})
		t.ss.subs = slices.Delete(t.ss.subs, i, i+1)
		return "Cancelled.", nil
	}
	if i := slices.IndexFunc(t.ss.watches, func(x Watch) bool { return x.ID == in.ID }); i >= 0 {
		t.s.emit(t.ss, "brain.hold", map[string]any{"event": "cancelled", "kind": HoldWatch, "hold": t.ss.watches[i]})
		t.ss.watches = slices.Delete(t.ss.watches, i, i+1)
		return "Cancelled.", nil
	}
	if i := slices.IndexFunc(t.ss.timers, func(x Timer) bool { return x.ID == in.ID }); i >= 0 {
		t.s.emit(t.ss, "brain.hold", map[string]any{"event": "cancelled", "kind": HoldTimer, "hold": t.ss.timers[i]})
		t.ss.timers = slices.Delete(t.ss.timers, i, i+1)
		return "Cancelled.", nil
	}
	return nil, t.refuse("cancel", fmt.Errorf("no subscription, watch or timer %q", in.ID))
}

type noIn struct{}

func (t *tools) listMine(context.Context, noIn) (any, error) {
	t.s.mu.Lock()
	defer t.s.mu.Unlock()
	return map[string]any{"subscriptions": t.ss.subs, "watches": t.ss.watches, "timers": t.ss.timers, "question": t.ss.question}, nil
}

type finishIn struct {
	Summary string `json:"summary" jsonschema:"one line for the record; the operator does not see it"`
	Outcome string `json:"outcome,omitempty" jsonschema:"done (the default) or failed: the job wasn't done"`
}

// Finish outcomes.
const (
	OutcomeDone   = "done"
	OutcomeFailed = "failed"
)

func (t *tools) finish(_ context.Context, in finishIn) (any, error) {
	t.s.mu.Lock()
	defer t.s.mu.Unlock()
	if t.ss.question != nil {
		return nil, t.refuse("finish", errors.New("you asked the operator a question: end your turn and wait for the answer instead of finishing"))
	}
	switch in.Outcome {
	case "", OutcomeDone:
	case OutcomeFailed:
		if t.ss.advised == 0 {
			return nil, t.refuse("finish", errors.New("before giving up, call stuck with the problem and what you tried: there may be another way"))
		}
	default:
		return nil, t.refuse("finish", fmt.Errorf("outcome is done or failed, not %q", in.Outcome))
	}
	if t.ss.origin == OriginFront && t.ss.notes == 0 {
		return nil, t.refuse("finish", errors.New("the operator asked for this and has not been told anything: send the result with note first (the summary is not shown to them), then finish"))
	}
	t.ss.finished, t.ss.summary, t.ss.outcome = true, in.Summary, in.Outcome
	return "Finished. End your turn.", nil
}
