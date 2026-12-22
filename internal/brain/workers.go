package brain

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aurimasniekis/go-wisp/internal/attachment"
	"github.com/aurimasniekis/go-wisp/internal/trace"
	"github.com/aurimasniekis/go-wisp/internal/worker"
)

// OriginWorker is a wake from one of the session's workers.
const OriginWorker = "worker"

// Workers runs the sessions' workers: interactive Claude Code in recorded
// terminals (internal/worker). *worker.Manager implements it.
type Workers interface {
	Start(ctx context.Context, spec worker.Spec) (worker.Info, error)
	Get(id string) (worker.Info, error)
	Screen(ctx context.Context, id string, history int) (string, error)
	Send(ctx context.Context, id, text string) error
	Decide(id, permission string, allow, always bool) error
	Stop(ctx context.Context, id string) (worker.Info, error)
	Listen(operator string, fn func(worker.Event)) (stop func())
}

// addWorkerTools registers the worker tools on a session's server.
func (s *Supervisor) addWorkerTools(srv *mcp.Server, t *tools) {
	add(srv, "start_worker", "Start a worker: Claude Code in its own terminal and working directory, for a job that needs code, files or commands. goal is its first message, written like a task for a capable engineer: what to do, what done looks like, what to give back. It knows its role and reports its result (text and files) and questions with its own tools, which wake you; you are also woken when it waits on a dialog, asks a permission, ends a turn without reporting or exits. It runs in auto mode: what the classifier can't settle asks you (a permission wake). The operator can watch its terminal.", t.startWorker)
	add(srv, "worker_status", "A worker's state: phase (starting, working, idle, blocked, finished, ...), turn count, pending permission requests and the rules granted so far.", t.workerStatus)
	add(srv, "worker_read", "The text on a worker's screen, with history lines of scrollback (default 0, up to 2000): read it to see what it did, asks or shows.", t.workerRead)
	add(srv, "worker_send", "Type a message for a worker, as a person at its terminal would: the next step, an answer to its question, a correction. It is queued when the worker is busy.", t.workerSend)
	add(srv, "decide_permission", "Answer a worker's permission request. allow=true needs the operator's yes to your question about it, after the request came; always=true also allows the same kind of call for the rest of the job. A request nobody answers in time is denied.", t.decidePermission)
	add(srv, "worker_stop", "Stop a worker: interrupt it and end its program. Stop it when its job is done, abandoned or going wrong.", t.workerStop)
}

func (t *tools) workers() (Workers, error) {
	if t.s.cfg.Workers == nil {
		return nil, errors.New("workers are not available here")
	}
	return t.s.cfg.Workers, nil
}

// mine returns the worker if it belongs to this session.
func (t *tools) mine(tool, id string) (Workers, worker.Info, error) {
	w, err := t.workers()
	if err != nil {
		return nil, worker.Info{}, t.refuse(tool, err)
	}
	in, err := w.Get(id)
	if err != nil || in.Thread != t.ss.thread || in.Operator != t.s.cfg.Operator {
		return nil, worker.Info{}, t.refuse(tool, fmt.Errorf("no worker %q in this session", id))
	}
	return w, in, nil
}

type startWorkerIn struct {
	Goal string `json:"goal" jsonschema:"the worker's first message: the task, what done looks like, and anything it must not do"`
	// Attachments are files the operator sent, copied into attachments/.
	Attachments []string `json:"attachments,omitempty" jsonschema:"ids of files the operator sent (f-...), copied into the worker's attachments/ folder"`
}

func (t *tools) startWorker(ctx context.Context, in startWorkerIn) (any, error) {
	w, err := t.workers()
	if err != nil {
		return nil, t.refuse("start_worker", err)
	}
	t.s.mu.Lock()
	finished := t.ss.finished
	t.s.mu.Unlock()
	if finished {
		return nil, t.refuse("start_worker", errors.New("this session has finished"))
	}
	files, err := t.attachmentFiles(in.Attachments)
	if err != nil {
		return nil, t.refuse("start_worker", err)
	}
	info, err := w.Start(ctx, worker.Spec{Operator: t.s.cfg.Operator, Thread: t.ss.thread, Goal: in.Goal, Files: files,
		Busy: func(worker, permission string) bool { return t.s.busy(t.ss, worker, permission) }})
	if full := (*worker.FullError)(nil); errors.As(err, &full) {
		return nil, t.refuse("start_worker", t.workersFull(full))
	}
	if err != nil {
		return nil, t.refuse("start_worker", err)
	}
	t.s.mu.Lock()
	if t.ss.workers == nil {
		t.ss.workers = map[string]bool{}
	}
	t.ss.workers[info.ID] = true
	t.s.mu.Unlock()
	return map[string]any{"worker": info.ID, "phase": info.Phase,
		"next": "End your turn: you are woken when the worker ends a turn, waits on something or exits."}, nil
}

// busy reports whether a worker's permission request is to wait: ss has a
// turn that runs, waits in line or is to be retried, or a question open that
// came before it could ask about the request. The request does not run out
// meanwhile: the operator may not have been asked yet, or their answer waits
// for the turn.
func (s *Supervisor) busy(ss *session, id, permission string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || ss.finished {
		return false
	}
	if ss.running || len(ss.queue) > 0 || len(ss.unseen) > 0 {
		return true
	}
	return ss.question != nil && ss.perms[id+"/"+permission].IsZero()
}

// waiting is a pending permission request the session knows of and has not
// asked the operator about.
type waiting struct {
	id string // the worker's
	p  worker.Permission
}

// unasked lists the waiting requests. s.mu is held.
func (s *Supervisor) unasked(ss *session) []waiting {
	var out []waiting
	for _, k := range slices.Sorted(maps.Keys(ss.perms)) {
		if !ss.perms[k].IsZero() {
			continue
		}
		id, permission, _ := strings.Cut(k, "/")
		in, err := s.cfg.Workers.Get(id)
		if err != nil {
			continue
		}
		if i := slices.IndexFunc(in.Pending, func(p worker.Permission) bool { return p.ID == permission }); i >= 0 {
			out = append(out, waiting{id, in.Pending[i]})
		}
	}
	return out
}

// told notes that the session knows of a worker's permission request, so a
// question it asks from now on may be about it. s.mu is held.
func (ss *session) told(worker, permission string) {
	if ss.perms == nil {
		ss.perms = map[string]time.Time{}
	}
	k := worker + "/" + permission
	if _, ok := ss.perms[k]; !ok {
		ss.perms[k] = time.Time{}
	}
}

// workersFull says what a session can do when no worker may be added.
func (t *tools) workersFull(full *worker.FullError) error {
	t.s.mu.Lock()
	mine := t.ss.workerNames()
	t.s.mu.Unlock()
	what := "None of them is yours: set wake_at and try again then, or do the work yourself."
	if mine != "" {
		what = "Yours: " + mine + ". Wait for one (end your turn: you are woken when it ends its turn), stop one you no longer need (worker_stop) and start again, or do the work yourself."
	}
	return fmt.Errorf("no worker was started: %d run now, over all jobs, and at most %d may. %s", full.Running, full.Max, what)
}

type workerIn struct {
	Worker string `json:"worker" jsonschema:"the worker id, w-..."`
}

func (t *tools) workerStatus(_ context.Context, in workerIn) (any, error) {
	_, info, err := t.mine("worker_status", in.Worker)
	if err != nil {
		return nil, err
	}
	t.s.mu.Lock()
	for _, p := range info.Pending {
		t.ss.told(info.ID, p.ID)
	}
	t.s.mu.Unlock()
	return workerView(info), nil
}

func workerView(in worker.Info) map[string]any {
	v := map[string]any{"worker": in.ID, "phase": in.Phase, "turn": in.Turn, "goal": in.Goal}
	if in.Blocked != "" {
		v["blocked_on"] = in.Blocked
	}
	if in.Title != "" {
		v["title"] = in.Title
	}
	if len(in.Pending) > 0 {
		v["pending_permissions"] = in.Pending
	}
	if len(in.Rules) > 0 {
		v["allowed_rules"] = in.Rules
	}
	if in.Ended != nil {
		v["ended"] = in.Reason
		if in.ExitCode != nil {
			v["exit_code"] = *in.ExitCode
		}
	}
	return v
}

type workerReadIn struct {
	Worker  string `json:"worker" jsonschema:"the worker id"`
	History int    `json:"history,omitempty" jsonschema:"lines of scrollback above the screen, up to 2000"`
}

func (t *tools) workerRead(ctx context.Context, in workerReadIn) (any, error) {
	w, _, err := t.mine("worker_read", in.Worker)
	if err != nil {
		return nil, err
	}
	text, err := w.Screen(ctx, in.Worker, min(max(in.History, 0), 2000))
	if err != nil {
		return nil, t.refuse("worker_read", err)
	}
	return text, nil
}

type workerSendIn struct {
	Worker      string   `json:"worker" jsonschema:"the worker id"`
	Text        string   `json:"text" jsonschema:"the message"`
	Attachments []string `json:"attachments,omitempty" jsonschema:"ids of the operator's files (f-...) to copy into the worker's attachments/ folder first"`
}

func (t *tools) workerSend(ctx context.Context, in workerSendIn) (any, error) {
	w, info, err := t.mine("worker_send", in.Worker)
	if err != nil {
		return nil, err
	}
	text := in.Text
	if len(in.Attachments) > 0 {
		files, err := t.attachmentFiles(in.Attachments)
		if err != nil {
			return nil, t.refuse("worker_send", err)
		}
		var names []string
		for i, f := range files {
			if _, err := os.Stat(filepath.Join(info.Dir, "attachments", f.Name)); err == nil {
				files[i].Name = in.Attachments[i] + "-" + f.Name // a file it already has keeps its name
			}
			names = append(names, "attachments/"+files[i].Name)
		}
		if err := worker.GiveFiles(info.Dir, files); err != nil {
			return nil, t.refuse("worker_send", err)
		}
		text += "\n\nFiles for you: " + strings.Join(names, ", ")
	}
	if err := w.Send(ctx, in.Worker, text); err != nil {
		return nil, t.refuse("worker_send", err)
	}
	return "Sent. End your turn: you are woken when the worker ends its turn.", nil
}

type decideIn struct {
	Worker     string `json:"worker" jsonschema:"the worker id"`
	Permission string `json:"permission" jsonschema:"the request id from the permission wake, p..."`
	Allow      bool   `json:"allow" jsonschema:"true only when the operator said yes"`
	Always     bool   `json:"always,omitempty" jsonschema:"with allow: allow this kind of call for the rest of the job"`
}

func (t *tools) decidePermission(_ context.Context, in decideIn) (any, error) {
	w, info, err := t.mine("decide_permission", in.Worker)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(info.Pending, func(p worker.Permission) bool { return p.ID == in.Permission })
	if i < 0 {
		return nil, t.refuse("decide_permission", fmt.Errorf("no pending request %q (it may have timed out and been denied)", in.Permission))
	}
	if in.Allow {
		t.s.mu.Lock()
		answered, asked := t.ss.answered, t.ss.perms[in.Worker+"/"+in.Permission]
		t.s.mu.Unlock()
		// Words that came before the session asked about this request answer
		// something else, however long either waited in line.
		if asked.IsZero() || !answered.After(asked) {
			return nil, t.refuse("decide_permission", errors.New("allow needs the operator's answer: ask them first (urgency high, no default), then decide when the answer wakes you"))
		}
	}
	if err := w.Decide(in.Worker, in.Permission, in.Allow, in.Always); err != nil {
		return nil, t.refuse("decide_permission", err)
	}
	if !in.Allow {
		return "Denied.", nil
	}
	if in.Always {
		return "Allowed, and for the rest of the job.", nil
	}
	return "Allowed once.", nil
}

func (t *tools) workerStop(ctx context.Context, in workerIn) (any, error) {
	w, _, err := t.mine("worker_stop", in.Worker)
	if err != nil {
		return nil, err
	}
	// The session stopped it: its end needs no wake.
	t.s.mu.Lock()
	delete(t.ss.workers, in.Worker)
	t.s.mu.Unlock()
	info, err := w.Stop(ctx, in.Worker)
	if err != nil && !errors.Is(err, worker.ErrFinished) {
		return nil, t.refuse("worker_stop", err)
	}
	if errors.Is(err, worker.ErrFinished) {
		return "It had already ended.", nil
	}
	return workerView(info), nil
}

// onWorker turns a worker's event into a brain.worker item and, for the
// ones a session acts on, a wake on the worker's thread.
func (s *Supervisor) onWorker(ev worker.Event) {
	in := ev.Worker
	var kept []string // the result's files, kept for note's files
	if r := ev.Report; ev.Kind == worker.EventReport && r != nil && r.Kind == worker.ReportResult && len(r.Files) > 0 {
		s.mu.Lock()
		mine := s.sessions[in.Thread] != nil
		s.mu.Unlock()
		if !mine {
			return // another supervisor's
		}
		kept = s.keepFiles(in, r.Files)
	}
	data := map[string]any{"event": ev.Kind, "worker": in.ID, "phase": in.Phase, "turn": in.Turn}
	switch ev.Kind {
	case worker.EventStarted:
		data["goal"] = in.Goal
	case worker.EventBlocked:
		data["blocked_on"] = in.Blocked
	case worker.EventPermission, worker.EventDecided:
		data["permission"] = ev.Permission
		if ev.Kind == worker.EventDecided {
			data["allowed"] = ev.Allowed
			if ev.Why != "" {
				data["why"] = ev.Why
			}
		}
	case worker.EventFinished:
		data["reason"] = in.Reason
		if in.ExitCode != nil {
			data["exit_code"] = *in.ExitCode
		}
	case worker.EventTakeover:
		data["by"] = in.TakenBy
	case worker.EventReport:
		data["report"], data["text"], data["files"] = ev.Report.Kind, ev.Report.Text, ev.Report.Files
		if len(kept) > 0 {
			data["kept"] = kept
		}
	}
	var text string
	switch ev.Kind {
	case worker.EventTurn:
		if in.TakenBy != "" {
			break // the person at the terminal goes on; the handback wakes the session
		}
		text = fmt.Sprintf("Worker %s ended turn %d without reporting and waits for its next message. Read its screen (worker_read), then send the next step (worker_send), or stop it (worker_stop) and tell the operator what came of it.", in.ID, in.Turn)
	case worker.EventReport:
		switch ev.Report.Kind {
		case worker.ReportResult:
			text = fmt.Sprintf("Worker %s reported its result:\n%s", in.ID, ev.Report.Text)
			if len(kept) > 0 {
				text += "\nIts files, kept for note's files: " + strings.Join(kept, ", ")
			}
			if len(kept) < len(ev.Report.Files) {
				text += "\nSome of its files could not be kept (see the brain.problem items)."
			}
			text += "\nCheck it, tell the operator (note: what they asked for whole in content, the files in files), and stop the worker (worker_stop) unless it needs a follow-up (worker_send)."
		case worker.ReportQuestion:
			text = fmt.Sprintf("Worker %s asks: %s\nAnswer it with worker_send if you know; otherwise ask the operator and send their answer.", in.ID, ev.Report.Text)
		}
	case worker.EventBlocked:
		if in.Blocked == "auth" {
			text = fmt.Sprintf("Worker %s cannot sign in to Claude: stop it and tell the operator.", in.ID)
		} else {
			text = fmt.Sprintf("Worker %s waits on a %s dialog. Read its screen (worker_read) and answer it with worker_send, or ask the operator.", in.ID, in.Blocked)
		}
	case worker.EventPermission:
		text = fmt.Sprintf("Worker %s asks permission (request %s) for %s. Ask the operator in plain words what it wants to do and why (ask, urgency high, no default); when their answer wakes you, call decide_permission. No answer in time denies it.", in.ID, ev.Permission.ID, ev.Permission.Summary)
	case worker.EventDecided:
		// Only what nobody decided: the session hears why. A person at the
		// terminal deals with a cut one, and the handback wakes the session.
		if ev.Why == "" || ev.Cut && in.TakenBy != "" {
			break
		}
		text = fmt.Sprintf("Worker %s's permission request %s (%s) was denied: %s. Nobody decided it, and an answer about it no longer counts.", in.ID, ev.Permission.ID, ev.Permission.Summary, ev.Why)
		if ev.Cut {
			text += " The worker may still be at its dialog, which can't be answered by typing, and hold its place: read its screen (worker_read), and if it waits there, stop it (worker_stop) and start another if the job is not done."
		} else {
			text += " The worker was told so and goes on without it: tell the operator if that matters to the job."
		}
	case worker.EventFinished:
		text = fmt.Sprintf("Worker %s ended (%s). Check the result and tell the operator.", in.ID, in.Reason)
	case worker.EventHandback:
		text = fmt.Sprintf("The operator worked in worker %s's terminal themselves and handed it back. Read its screen (worker_read) to see what changed, then carry on, or stop it if the job is done.", in.ID)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ss := s.sessions[in.Thread]
	if ss == nil {
		return // another supervisor's (the playground's or the live one's)
	}
	now := s.now()
	s.cfg.Sink.Emit(trace.Item{ID: trace.NewID(now), TS: now, Trace: s.cfg.Operator, Thread: in.Thread, Span: ss.span,
		Actor: trace.Actor{Kind: trace.ActorBrain, Model: ss.model, Session: ss.claudeID}, Type: "brain.worker", Data: data})
	if ev.Kind == worker.EventStarted {
		if ss.workers == nil {
			ss.workers = map[string]bool{}
		}
		ss.workers[in.ID] = true
	}
	if ev.Kind == worker.EventFinished {
		if !ss.workers[in.ID] {
			return // the session stopped it
		}
		delete(ss.workers, in.ID)
	}
	if ev.Kind == worker.EventReport && text != "" {
		if ss.reported == nil {
			ss.reported = map[string]bool{}
		}
		ss.reported[in.ID] = true // the turn it ends next needs no wake
	}
	if ev.Kind == worker.EventTurn && ss.reported[in.ID] {
		delete(ss.reported, in.ID)
		return
	}
	if text == "" || ss.state == StateDone || ss.finished || s.closed {
		return
	}
	s.enqueue(ss, Wake{Origin: OriginWorker, Ref: in.ID, Text: text, Data: workerWakeData(ev)}, "worker "+in.ID)
}

func workerWakeData(ev worker.Event) map[string]any {
	d := map[string]any{"worker": ev.Worker.ID, "event": ev.Kind}
	if ev.Permission != nil {
		d["permission"] = ev.Permission.ID
		d["tool"] = ev.Permission.Tool
	}
	return d
}

// stopWorkers stops a finished session's live workers. s.mu is held.
func (s *Supervisor) stopWorkers(ss *session) {
	if s.cfg.Workers == nil || len(ss.workers) == 0 {
		return
	}
	ids := slices.Sorted(maps.Keys(ss.workers))
	ss.workers = nil
	w := s.cfg.Workers
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		for _, id := range ids {
			if _, err := w.Stop(ctx, id); err != nil && !errors.Is(err, worker.ErrFinished) && !errors.Is(err, worker.ErrNotFound) {
				s.cfg.Log.Warn("brain: stop worker", "worker", id, "err", err)
			}
		}
	}()
}

// workerNames lists a session's live workers for the envelope. s.mu is held.
func (ss *session) workerNames() string {
	return strings.Join(slices.Sorted(maps.Keys(ss.workers)), " ")
}

// keepFiles uploads a worker's reported files (paths in its folder) as the
// operator's attachments, for note's files: it returns "f-… (name, kind)"
// for each one kept and records a problem for the rest.
func (s *Supervisor) keepFiles(in worker.Info, files []string) []string {
	if s.cfg.Attachments == nil {
		return nil
	}
	var out []string
	for _, rel := range files {
		desc, err := s.keepFile(in, rel)
		if err != nil {
			s.mu.Lock()
			ss := s.sessions[in.Thread]
			s.emit(ss, "brain.problem", map[string]any{"error": err.Error(), "worker": in.ID, "file": rel})
			s.mu.Unlock()
			continue
		}
		out = append(out, desc)
	}
	return out
}

func (s *Supervisor) keepFile(in worker.Info, rel string) (string, error) {
	path, err := inside(in.Dir, rel)
	if err != nil {
		return "", err
	}
	f, err := os.Open(path) //nolint:gosec // checked to be in the worker's folder
	if err != nil {
		return "", fmt.Errorf("%s: %w", rel, err)
	}
	defer f.Close()
	st, err := f.Stat()
	switch {
	case err != nil:
		return "", err
	case !st.Mode().IsRegular():
		return "", fmt.Errorf("%s is not a file", rel)
	case st.Size() > attachment.MaxSize:
		return "", fmt.Errorf("%s is %s: the most is %s", rel, attachment.HumanSize(st.Size()), attachment.HumanSize(attachment.MaxSize))
	}
	a, err := s.cfg.Attachments.Upload(attachment.Attachment{Operator: s.cfg.Operator, Name: filepath.Base(path), Source: "worker", Message: in.ID}, f)
	if err != nil {
		return "", fmt.Errorf("%s: %w", rel, err)
	}
	return fmt.Sprintf("%s (%s, %s)", a.ID, a.Name, a.Kind), nil
}
