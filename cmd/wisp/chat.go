package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/brain"
	"github.com/aurimasniekis/go-wisp/internal/conversation"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/front/claude"
	"github.com/aurimasniekis/go-wisp/internal/hub"
	"github.com/aurimasniekis/go-wisp/internal/prompts"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

const chatHelp = `Type a message to send it on the current source. Commands:
  /source <id>                       switch the source you talk on
  /status <field>=<value> ...        change the status (<field>= clears it)
  /live <source> on|off              start or end a call
  /note <kind> [urgency] [thread=<job>] <text>
                                     a note from a job (Front only): kind tell, ask, call or hold
With the brain:
  /event <subject> [<json data>]     a Pulse event, such as /event evt.home.door.opened {"door":"back"}
  /state <name> <value>              a Pulse state change, such as /state home.away true
  /wake <job> <text>                 an outside system's message for a job
  /sessions                          the brain's sessions
  /help, /quit
`

// chatCmd talks to the Front from the terminal, as the operator on one
// source at a time. Every turn is stored as items.
func chatCmd(ctx context.Context, args []string, in io.Reader, out io.Writer) error {
	fs := flag.NewFlagSet("chat", flag.ContinueOnError)
	db := dbFlag(fs)
	operatorID := fs.String("operator", "", "operator id (default: the first)")
	source := fs.String("source", "web_chat", "source to start on")
	withBrain := fs.Bool("brain", true, "run the brain when the setup has its image (it needs a credential too)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	conn, err := openDB(ctx, *db)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	d, err := setup.Load(ctx, conn)
	if err != nil {
		return err
	}
	c, p, o, err := d.For(*operatorID)
	if err != nil {
		return err
	}
	if _, ok := c.Source(*source); !ok {
		return fmt.Errorf("unknown source %q", *source)
	}
	items := trace.NewDBSink(conn, nil)
	defer items.Close()
	sink, err := conversation.New(ctx, conversation.Config{DB: conn, Next: items, Settings: d.Conversations})
	if err != nil {
		return err
	}
	defer sink.Close()
	sweepCtx, stopSweep := context.WithCancel(ctx)
	defer stopSweep()
	go sink.Run(sweepCtx, time.Minute)
	fcfg := front.Config{Catalog: c, Persona: p, Operator: o, Sink: sink,
		Start: claude.Starter(claude.Config{Bare: c.Settings.Bare, MaxBudgetUSD: c.Settings.MaxBudgetUSD})}
	ch := &chat{c: c, out: out, source: *source, status: front.Status{}, states: map[string]string{}}

	loc, err := o.Location()
	if err != nil {
		return err
	}
	ch.loc = loc
	var brainNote string
	if *withBrain && d.Brain.Image != "" {
		eng, stop, err := startBrain(ctx, d)
		if err != nil {
			return fmt.Errorf("brain: %w (--brain=false talks to the Front alone)", err)
		}
		defer func() { _ = stop() }()
		h, err := hub.New(hub.Config{Front: fcfg, Deliver: ch.deliver,
			Brain: brain.Config{Engine: eng, Model: d.Brain.Model, Location: loc, TurnTimeout: d.Brain.TurnTimeout,
				AskWait: d.Brain.AskWait, Routines: d.Brain.Routines, Prompt: d.BrainPrompt, PromptRef: d.Prompts[prompts.Brain]}})
		if err != nil {
			return err
		}
		defer func() { _ = h.Close() }()
		runCtx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { defer close(done); h.Run(runCtx) }()
		defer func() { cancel(); <-done }()
		ch.h, ch.hub = h, h
		brainNote = fmt.Sprintf(" The brain runs in %s.", d.Brain.Image)
		if len(d.Brain.MCP) > 0 {
			brainNote += fmt.Sprintf(" Its sessions get the MCP servers %s.", strings.Join(d.Brain.MCP, ", "))
		}
	} else {
		f, err := front.New(fcfg)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		ch.h = f
		brainNote = " The brain is off (--brain=false, or no image in the setup): tasks are only printed."
	}

	ch.printf("%s, talking to %s as %s on %s.%s /help for commands.\n", p.Name, o.CallAs, o.ID, *source, brainNote)
	sc := bufio.NewScanner(in)
	for {
		ch.printf("%s> ", ch.source)
		if !sc.Scan() {
			ch.printf("\n")
			return sc.Err()
		}
		quit, err := ch.line(ctx, strings.TrimSpace(sc.Text()))
		if err != nil {
			ch.printf("! %v\n", err)
		}
		if quit || ctx.Err() != nil {
			return nil
		}
	}
}

// handler runs a Front turn: the Front alone, or the hub with the brain.
type handler interface {
	Handle(ctx context.Context, in front.Input) (front.Output, error)
}

type chat struct {
	h      handler
	hub    *hub.Hub // nil without the brain
	c      front.Catalog
	source string
	status front.Status
	states map[string]string // Pulse states set by hand
	loc    *time.Location    // the operator's zone
	n      int

	mu  sync.Mutex // out is written by the loop and by deliver
	out io.Writer
}

func (ch *chat) printf(format string, a ...any) {
	ch.mu.Lock()
	defer ch.mu.Unlock()
	fmt.Fprintf(ch.out, format, a...)
}

// deliver prints what the brain's notes made the Front say, between
// prompts.
func (ch *chat) deliver(out front.Output) {
	ch.mu.Lock()
	src := ch.source
	ch.mu.Unlock()
	ch.printf("\n")
	ch.print(out)
	ch.printf("%s> ", src)
}

func (ch *chat) nextID(prefix string) string {
	ch.n++
	return prefix + strconv.Itoa(ch.n)
}

func (ch *chat) line(ctx context.Context, line string) (bool, error) {
	if line == "" {
		return false, nil
	}
	if !strings.HasPrefix(line, "/") {
		return false, ch.turn(ctx, front.Input{Msgs: []front.Msg{{ID: ch.nextID("chat-"), Source: ch.source, Text: line}}})
	}
	cmd, rest, _ := strings.Cut(line, " ")
	words := strings.Fields(rest)
	switch cmd {
	case "/quit", "/exit":
		return true, nil
	case "/help":
		ch.printf("%s", chatHelp)
	case "/source":
		if len(words) != 1 {
			return false, fmt.Errorf("usage: /source <id>")
		}
		if _, ok := ch.c.Source(words[0]); !ok {
			return false, fmt.Errorf("unknown source %q", words[0])
		}
		ch.mu.Lock()
		ch.source = words[0]
		ch.mu.Unlock()
	case "/status":
		next := maps.Clone(ch.status)
		for _, w := range words {
			k, v, ok := strings.Cut(w, "=")
			if !ok {
				return false, fmt.Errorf("usage: /status <field>=<value>")
			}
			if v == "" {
				delete(next, k)
			} else {
				next[k] = v
			}
		}
		if err := ch.turn(ctx, front.Input{Status: next}); err != nil {
			return false, err
		}
		ch.status = next
		ch.printf("status: %s\n", ch.statusText())
	case "/live":
		if len(words) != 2 || (words[1] != "on" && words[1] != "off") {
			return false, fmt.Errorf("usage: /live <source> on|off")
		}
		return false, ch.turn(ctx, front.Input{Live: map[string]bool{words[0]: words[1] == "on"}})
	case "/event", "/state", "/wake", "/sessions":
		if ch.hub == nil {
			return false, fmt.Errorf("%s needs the brain", cmd)
		}
		return false, ch.brainCmd(cmd, rest, words)
	case "/note":
		if len(words) < 2 {
			return false, fmt.Errorf("usage: /note <kind> [urgency] [thread=<job>] <text>")
		}
		n := front.Note{ID: ch.nextID("note-"), Kind: words[0]}
		words = words[1:]
		if slices.Contains([]string{"low", "normal", "high"}, words[0]) {
			n.Urgency, words = words[0], words[1:]
		}
		if len(words) > 0 && strings.HasPrefix(words[0], "thread=") {
			n.Thread, words = strings.TrimPrefix(words[0], "thread="), words[1:]
		}
		n.Text = strings.Join(words, " ")
		return false, ch.turn(ctx, front.Input{Notes: []front.Note{n}})
	default:
		return false, fmt.Errorf("unknown command %s; /help lists them", cmd)
	}
	return false, nil
}

func (ch *chat) statusText() string {
	var parts []string
	for _, k := range slices.Sorted(maps.Keys(ch.status)) {
		parts = append(parts, k+"="+ch.status[k])
	}
	if len(parts) == 0 {
		return "(none)"
	}
	return strings.Join(parts, " ")
}

func (ch *chat) turn(ctx context.Context, in front.Input) error {
	out, err := ch.h.Handle(ctx, in)
	if err != nil {
		return err
	}
	ch.print(out)
	return nil
}

func (ch *chat) print(out front.Output) {
	for _, d := range out.Deliveries {
		ch.printf("  [%s → %s] %s\n", d.Kind, d.Target, d.Text)
		if d.Bubble != "" {
			ch.printf("  [bubble] %s\n", d.Bubble)
		}
	}
	for _, t := range out.Tasks {
		what := "continue " + t.Thread
		if t.New {
			what = t.Ability + ", job " + t.Thread
		}
		ch.printf("  [task: %s] %s\n", what, t.Text)
	}
	for _, p := range out.Problems {
		ch.printf("  ! %s\n", p)
	}
}

// brainCmd fires a Pulse event, a state change or an outside message by
// hand, or lists the brain's sessions.
func (ch *chat) brainCmd(cmd, rest string, words []string) error {
	b := ch.hub.Brain()
	switch cmd {
	case "/event":
		subject, raw, _ := strings.Cut(strings.TrimSpace(rest), " ")
		if subject == "" {
			return fmt.Errorf("usage: /event <subject> [<json data>]")
		}
		var data map[string]any
		if raw = strings.TrimSpace(raw); raw != "" {
			if err := json.Unmarshal([]byte(raw), &data); err != nil {
				return fmt.Errorf("event data: %w", err)
			}
		}
		b.OnEvent(brain.Event{ID: ch.nextID("evt-"), Subject: subject, At: time.Now(), Data: data})
	case "/state":
		if len(words) != 2 {
			return fmt.Errorf("usage: /state <name> <value>")
		}
		old := ch.states[words[0]]
		ch.states[words[0]] = words[1]
		b.OnState(brain.State{Name: words[0], Value: old}, brain.State{Name: words[0], Value: words[1], Since: time.Now()})
	case "/wake":
		if len(words) < 2 {
			return fmt.Errorf("usage: /wake <job> <text>")
		}
		return b.Wake(brain.Wake{Thread: words[0], Text: strings.Join(words[1:], " ")})
	case "/sessions":
		ss := b.Sessions()
		if len(ss) == 0 {
			ch.printf("  (no sessions)\n")
		}
		for _, s := range ss {
			ch.printf("  %s  %-8s %d turns, $%.3f  %s\n", s.Thread, s.State, s.Turns, s.CostUSD, s.Purpose)
			if q := s.Question; q != nil {
				ch.printf("      asking until %s: %s\n", q.Expires.In(ch.loc).Format("15:04"), q.Text)
			}
			for _, h := range s.Subs {
				ch.printf("      sub %s\n", h.Subject)
			}
			for _, h := range s.Watches {
				ch.printf("      watch %s %s\n", h.Name, h.Cond)
			}
			for _, h := range s.Timers {
				ch.printf("      timer %s\n", h.At.In(ch.loc).Format("Mon 15:04"))
			}
			if s.Error != "" {
				ch.printf("      error: %s\n", s.Error)
			}
		}
	}
	return nil
}
