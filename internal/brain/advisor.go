package brain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/aurimasniekis/go-wisp/internal/claudefail"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

// The advisor: when a session is stuck (something failed and it is about to
// tell the operator it couldn't), it calls stuck, and a fresh session of a
// stronger model (Opus) reads the request, what happened and the tools at
// hand, and says what to do instead. It can't act: every tool is denied to
// it. A session finishing as failed must have asked it first.

// DefaultAdvisorModel is the advisor's model when Config.AdvisorModel is
// empty.
const DefaultAdvisorModel = "claude-opus-5-5"

// MaxAdvice is how many times one session may ask the advisor.
const MaxAdvice = 2

// adviceTimeout bounds one advisor run.
var adviceTimeout = 4 * time.Minute // a variable for the tests

// historyLines is how much of a session's record the advisor reads.
const historyLines = 60

// advisorDeny are the tools the advisor may not use, besides every MCP
// server's: it only reads what it is given and answers.
var advisorDeny = []string{"Bash", "Write", "Edit", "MultiEdit", "NotebookEdit", "WebFetch", "WebSearch", "Task", "Agent",
	"Read", "Glob", "Grep", "LS", "TodoWrite", "KillShell", "BashOutput"}

// brainTools describes the session's own tools for the advisor.
const brainTools = `note (tell the operator, through their assistant), ask (one question for the operator), subscribe / watch_state (Pulse events and states), wake_at (wake later), cancel, list_mine, finish, stuck (this advice); with workers: start_worker (a Claude Code worker with the web, a shell and the workers' services, for anything the services don't cover), worker_status, worker_read, worker_send, worker_stop; attachments (the files the operator sent)`

// remember keeps a line of the session's record for the advisor.
func (ss *session) remember(typ string, data any) {
	var line string
	switch typ {
	case "brain.wake":
		if w, ok := data.(Wake); ok {
			line = fmt.Sprintf("wake (%s): %s", w.Origin, w.Text)
		}
	case "brain.tool_call":
		if tc, ok := data.(ToolCall); ok {
			line = fmt.Sprintf("tool %s %s", tc.Name, string(tc.Input))
			if tc.Output != "" {
				status := "→"
				if tc.IsError {
					status = "→ error:"
				}
				line += " " + status + " " + clip(tc.Output, 400)
			}
		}
	case "brain.note":
		// That a job waited tells the operator nothing about it.
		if n, ok := data.(front.Note); ok && !n.Waiting {
			line = fmt.Sprintf("note %s: %s", n.Kind, n.Text)
		}
	case "brain.problem", "brain.worker":
		b, _ := json.Marshal(data)
		line = strings.TrimPrefix(typ, "brain.") + " " + string(b)
	}
	if line == "" {
		return
	}
	ss.hmu.Lock()
	defer ss.hmu.Unlock()
	ss.history = append(ss.history, clip(line, 700))
	if len(ss.history) > historyLines {
		ss.history = slices.Clone(ss.history[len(ss.history)-historyLines:])
	}
}

// clip shortens s to about n bytes, on a rune boundary.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}

type stuckIn struct {
	Problem string `json:"problem" jsonschema:"what you can't do and why, as it looks to you"`
	Tried   string `json:"tried,omitempty" jsonschema:"what you tried this turn and what came back"`
}

func (t *tools) stuck(ctx context.Context, in stuckIn) (any, error) {
	if strings.TrimSpace(in.Problem) == "" {
		return nil, t.refuse("stuck", errors.New("say what the problem is"))
	}
	t.s.mu.Lock()
	if t.ss.advised >= MaxAdvice {
		t.s.mu.Unlock()
		return nil, t.refuse("stuck", fmt.Errorf("you had advice %d times already: decide yourself now", MaxAdvice))
	}
	t.ss.advised++
	// What this turn said so far would tell the operator it failed: it is
	// withdrawn; tell them again once you know.
	var withdrawn []string
	var keep []front.Note
	for _, n := range t.ss.outbox {
		if n.Kind == front.NoteAsk || n.Reminds != "" {
			keep = append(keep, n) // its question is open, and has to reach them
			continue
		}
		withdrawn = append(withdrawn, n.ID)
	}
	t.ss.outbox = keep
	t.ss.notes -= len(withdrawn)
	if len(withdrawn) > 0 {
		// They told the operator nothing: what was owed before them is again.
		t.ss.owed, t.ss.turnOwes = t.ss.owed || t.ss.unsaid.owed, t.ss.turnOwes || t.ss.unsaid.turnOwes
		t.ss.informed = t.ss.unsaid.informed
	}
	t.s.mu.Unlock()

	advice, cost, err := t.s.advise(ctx, t.ss, in)
	data := map[string]any{"problem": in.Problem, "tried": in.Tried, "cost_usd": cost}
	if len(withdrawn) > 0 {
		data["withdrawn"] = withdrawn
	}
	if err != nil {
		data["error"] = err.Error()
		t.s.mu.Lock()
		t.s.emit(t.ss, "brain.advice", data)
		t.s.mu.Unlock()
		if len(withdrawn) > 0 {
			return nil, fmt.Errorf("no advice (%w): decide yourself. %s", err, withdrawnNote(len(withdrawn)))
		}
		return nil, fmt.Errorf("no advice (%w): decide yourself", err)
	}
	data["advice"] = advice
	t.s.mu.Lock()
	t.s.emit(t.ss, "brain.advice", data)
	t.s.mu.Unlock()
	msg := "Advice:\n" + advice
	if len(withdrawn) > 0 {
		msg += "\n\n" + withdrawnNote(len(withdrawn))
	}
	return msg, nil
}

func withdrawnNote(n int) string {
	return fmt.Sprintf("The %d note(s) of this turn not sent yet were withdrawn: tell the operator again once you know what is true.", n)
}

// advise runs the advisor once for a stuck session and returns its answer
// and cost.
func (s *Supervisor) advise(ctx context.Context, ss *session, in stuckIn) (string, float64, error) {
	s.mu.Lock()
	ss.adviceSeq++
	thread := fmt.Sprintf("%s-advice-%d", ss.thread, ss.adviceSeq)
	s.mu.Unlock()
	return s.consult(ctx, thread, advisorPrompt, s.adviceEnvelope(ss, in))
}

// Consult runs the advisor's model once on text with prompt, with every
// tool denied, and returns its answer and cost: advice for another part of
// the assistant (the Front's turn that still leaves something unanswered).
func (s *Supervisor) Consult(ctx context.Context, prompt, text string) (string, float64, error) {
	return s.consult(ctx, "advice-"+trace.NewID(s.now()), prompt, text)
}

func (s *Supervisor) consult(ctx context.Context, thread, prompt, text string) (string, float64, error) {
	ctx, cancel := context.WithTimeout(ctx, adviceTimeout)
	defer cancel()
	deny := slices.Clone(advisorDeny)
	for _, name := range s.cfg.MCP {
		deny = append(deny, "mcp__"+name)
	}
	model := s.cfg.AdvisorModel
	if model == "" {
		model = DefaultAdvisorModel
	}
	conv, err := s.cfg.Engine.Start(ctx, StartSpec{Thread: thread, Model: model, Prompt: prompt, Deny: deny})
	if err != nil {
		return "", 0, err
	}
	defer func() { _ = conv.Close() }()
	res, err := conv.Turn(ctx, text, nil)
	if err != nil {
		return "", res.CostUSD, err
	}
	answer := strings.TrimSpace(res.Text)
	if answer == "" {
		return "", res.CostUSD, errors.New("the advisor said nothing")
	}
	return answer, res.CostUSD, nil
}

// adviceEnvelope is the advisor's one turn: the session's job, its record,
// the problem and the tools at hand.
func (s *Supervisor) adviceEnvelope(ss *session, in stuckIn) string {
	s.mu.Lock()
	purpose, origin, workers := ss.purpose, ss.origin, s.cfg.Workers != nil
	s.mu.Unlock()
	ss.hmu.Lock()
	history := slices.Clone(ss.history)
	ss.hmu.Unlock()
	var b strings.Builder
	fmt.Fprintf(&b, "<job origin=%q>%s</job>\n", origin, purpose)
	b.WriteString("<record>\n")
	for _, l := range history {
		b.WriteString(l + "\n")
	}
	b.WriteString("</record>\n")
	fmt.Fprintf(&b, "<problem>%s</problem>\n", in.Problem)
	if in.Tried != "" {
		fmt.Fprintf(&b, "<tried>%s</tried>\n", in.Tried)
	}
	b.WriteString("<tools>\n")
	fmt.Fprintf(&b, "brain: %s\n", brainTools)
	if !workers {
		b.WriteString("(no workers in this setup)\n")
	}
	var services map[string][]string
	if s.cfg.ServiceTools != nil {
		services = s.cfg.ServiceTools()
	}
	for _, name := range s.cfg.MCP {
		tools := services[name]
		if len(tools) == 0 {
			fmt.Fprintf(&b, "%s: (its tool list is unknown)\n", name)
			continue
		}
		fmt.Fprintf(&b, "%s: %s\n", name, strings.Join(tools, ", "))
	}
	b.WriteString("</tools>\n")
	return b.String()
}

const advisorPrompt = `# You advise a stuck brain session

A personal assistant has a brain: sessions that do jobs for one person, the operator, with tools, and tell the operator through their assistant. One session is stuck: something failed and it is about to tell the operator it couldn't do the job, or its turn failed or ended without doing the job or telling the operator anything. You get its job (the operator's request as the assistant passed it on), its record (wakes, tool calls and what came back, notes, problems, worker reports), the problem as it sees it, and every tool it has, by service. You can't act or look anything up: you read and answer.

Find the way through, if there is one:

1. Re-read the request. Sessions often fail by doing the wrong job. A request to tell, ask or hand something to another agent, team, space or person ("tell the X space to clean up …", "ask Tom to …") is done by passing it on with that service's tools (a task, a message, an inbox item, a text): the receiver does the work with its own access, not the session. A request to note or remember something is a record, not an action.
2. Look at the tools it has, by name, and pick the one that does the job: the operator's services first, a worker for anything they don't cover (the web, a shell, files), the operator last.
3. Check what failed: a wrong argument, a missing id the services can find, a refusal that says what to do instead, a step in the wrong order.
4. Only if nothing can work: say so, and what the session should tell the operator, honestly: what was tried and what would make it work. Its own limits are not facts about others: never let it write that someone else is blocked because it was.

Answer in plain words, at most 150 words: what the operator most likely wants, then the next steps with the exact tool names. No permission asks, no preamble.
`

// MaxRescue is how often a session is rescued (see needsRescue).
const MaxRescue = 1

// needsRescue marks a session whose turn failed (or ended) leaving the
// operator without an answer: once, it is woken again with the advisor's
// advice; after that the operator is told it stopped. A session the
// operator is not waiting on needs nothing. One that told them something
// before may leave later words (a "thanks") without an answer: its rescue
// says so, and is the turn that decides. A failure that another turn, and the
// advisor, would only meet again is told at once. s.mu is held.
func (s *Supervisor) needsRescue(ss *session, why string, err error) {
	if !ss.turnOwes {
		return
	}
	thanks := err == nil && ss.informed
	if thanks && ss.rescuing {
		ss.owed = slices.ContainsFunc(ss.queue, func(w Wake) bool { return w.Origin == OriginFront })
		return
	}
	cause, _ := claudefail.Of(err)
	if !cause.Lasting() && (ss.rescued < MaxRescue || thanks) {
		ss.rescue, ss.rescueID = why, trace.NewID(s.now())
		ss.rescued++
		return
	}
	// Rescued already: the operator hears that it stopped, from the Front.
	// A message of theirs that waits for its turn is still owed an answer.
	ss.owed = slices.ContainsFunc(ss.queue, func(w Wake) bool { return w.Origin == OriginFront })
	now := s.now()
	// The Front passes a note on as it is when it can't say it itself, so it
	// reads for the operator too, with no error text.
	said := "ended without saying anything, with nothing left to wait for"
	if err != nil {
		said = "failed, because " + claudefail.Reason(err, now, s.cfg.Location)
	}
	// A session that never had a turn did nothing; one that had may have done part.
	done := "It isn't finished, and part of it may already be done: check before asking for it again."
	if ss.turns == 0 {
		done = "It was not done."
	}
	n := front.Note{ID: trace.NewID(now), Thread: ss.thread, Kind: front.NoteTell, Urgency: UrgencyNormal, At: now,
		Text: fmt.Sprintf("This job stopped without a result: its last turn %s. The job was: %s. %s", said, clip(ss.purpose, 300), done)}
	ss.notes++
	ss.informed = false
	s.emit(ss, "brain.note", n)
	ss.outbox = append(ss.outbox, n)
}

const rescueAsk = "Do the job now, or tell the operator what happened with note; then finish."

// rescueText is what a rescue wake says before any advice.
func (ss *session) rescueText(why string) string {
	text := fmt.Sprintf("Your last turn %s. The operator asked for this and has heard nothing back.", why)
	if ss.informed {
		text += " If all they wrote since your last note needs no answer (thanks, say), end your turn without a note."
	}
	return text
}

// givenAgain says the rescue turn has the words of the turn that failed. s.mu
// is held.
func (ss *session) givenAgain() string {
	if !slices.ContainsFunc(ss.unseen, func(w Wake) bool { return w.Heard }) {
		return ""
	}
	return "\n\nWhat the operator wrote in that turn is given again here, in the wakes marked again. Check what was already done before you repeat it."
}

// rescueWake asks the advisor about a session that needs rescuing and
// wakes it with the advice.
func (s *Supervisor) rescueWake(ss *session, why string) {
	problem := "the session's last turn " + why + "; the operator asked for this and has heard nothing"
	advice, cost, err := s.advise(s.ctx, ss, stuckIn{Problem: problem})
	data := map[string]any{"problem": problem, "cost_usd": cost, "rescue": true}
	s.mu.Lock()
	text := ss.rescueText(why)
	s.mu.Unlock()
	if err != nil {
		data["error"] = err.Error()
	} else {
		data["advice"] = advice
		text += "\n\nAdvice from a stronger model:\n" + advice
	}
	text += "\n\n" + rescueAsk
	s.mu.Lock()
	defer s.mu.Unlock()
	text += ss.givenAgain()
	ss.rescue = ""
	s.emit(ss, "brain.advice", data)
	// Once closed it starts no turn, but is saved and comes after the restart.
	s.enqueue(ss, Wake{ID: ss.rescueID, Origin: OriginRescue, Text: text}, "rescue")
}
