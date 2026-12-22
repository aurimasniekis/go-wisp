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

	"github.com/aurimasniekis/go-wisp/internal/assistant"
	"github.com/aurimasniekis/go-wisp/internal/brain"
	"github.com/aurimasniekis/go-wisp/internal/conversation"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/status"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

const chatHelp = `Type a message to send it on the current source. Commands:
  /source <id>                       switch the source you talk on
  /status <field>=<value> ...        change a status field set directly (<field>= clears it)
  /live <source> on|off              start or end a call
  /note <kind> [urgency] [thread=<job>] <text>
                                     a note from a job (Front only): kind tell, ask, call or hold
  /event <subject> [<json data>]     a Pulse event, such as /event evt.home.door.opened {"door":"back"}
  /state <name> <value>              a Pulse state change, such as /state car.driving true
                                     (both feed the computed status fields, and the brain when it runs)
With the brain:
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
	brainLimits := limitFlags(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := brainLimits(); err != nil {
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
	ch := &chat{out: out, source: *source, status: front.Status{}}
	lookup, check, err := secretLookup(ctx, conn, *db, out)
	if err != nil {
		return err
	}
	a, err := assistant.Start(ctx, d, assistant.Options{Operator: *operatorID, Sink: sink, Brain: *withBrain, Deliver: ch.deliver, Lookup: lookup, SecretCheck: check})
	if err != nil {
		return fmt.Errorf("%w (--brain=false talks to the Front alone)", err)
	}
	defer func() { _ = a.Close() }()
	if _, ok := a.Catalog.Source(*source); !ok {
		return fmt.Errorf("unknown source %q", *source)
	}
	ch.h, ch.a, ch.brain, ch.c, ch.loc = a, a, a.Brain(), a.Catalog, a.Location
	p, o := a.Persona, a.Operator
	brainNote := " The brain is off (--brain=false, or no image in the setup): tasks are only printed."
	if ch.brain != nil {
		brainNote = fmt.Sprintf(" The brain runs in %s.", d.Brain.Image)
		if len(d.Brain.MCP) > 0 {
			brainNote += fmt.Sprintf(" Its sessions get the MCP servers %s.", strings.Join(d.Brain.MCP, ", "))
		}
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
	a      *assistant.Assistant
	brain  *brain.Supervisor // nil without the brain
	c      front.Catalog
	source string
	status front.Status
	loc    *time.Location // the operator's zone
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
		return false, ch.turn(ctx, front.Input{Msgs: []front.Msg{{ID: ch.nextID("chat-"), Source: ch.source, Text: line, At: time.Now()}}})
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
		_, computed := ch.a.Status()
		ch.printf("status: %s (computed: %s)\n", ch.statusText(), statusLine(computed))
	case "/live":
		if len(words) != 2 || (words[1] != "on" && words[1] != "off") {
			return false, fmt.Errorf("usage: /live <source> on|off")
		}
		return false, ch.turn(ctx, front.Input{Live: map[string]bool{words[0]: words[1] == "on"}})
	case "/event", "/state":
		return false, ch.worldCmd(ctx, cmd, rest, words)
	case "/wake", "/sessions":
		if ch.brain == nil {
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

func (ch *chat) statusText() string { return statusLine(ch.status) }

func statusLine(st front.Status) string {
	var parts []string
	for _, k := range slices.Sorted(maps.Keys(st)) {
		parts = append(parts, k+"="+st[k])
	}
	if len(parts) == 0 {
		return "(none)"
	}
	return strings.Join(parts, " ")
}

func (ch *chat) turn(ctx context.Context, in front.Input) error {
	out, err := ch.h.Handle(ctx, in)
	if err != nil {
		// A failed turn still says why it couldn't answer.
		ch.print(front.Output{Deliveries: out.Deliveries})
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
			what = "new job " + t.Thread
		}
		ch.printf("  [task: %s] %s\n", what, t.Text)
	}
	for _, p := range out.Problems {
		ch.printf("  ! %s\n", p)
	}
}

// worldCmd fires a Pulse event or a state change by hand: the brain gets it
// when it runs, and the computed status follows it.
func (ch *chat) worldCmd(ctx context.Context, cmd, rest string, words []string) error {
	_, was := ch.a.Status()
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
		if err := ch.a.Event(ctx, ch.nextID("evt-"), subject, data, time.Now()); err != nil {
			return err
		}
	case "/state":
		if len(words) != 2 {
			return fmt.Errorf("usage: /state <name> <value>")
		}
		if err := ch.a.State(ctx, words[0], status.Parse(words[1]), time.Now()); err != nil {
			return err
		}
	}
	if _, now := ch.a.Status(); !now.Equal(was) {
		ch.printf("computed status: %s\n", statusLine(now))
	}
	return nil
}

// brainCmd sends an outside message by hand, or lists the brain's sessions.
func (ch *chat) brainCmd(cmd, _ string, words []string) error {
	b := ch.brain
	switch cmd {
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
