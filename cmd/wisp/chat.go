package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/front/claude"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

const chatHelp = `Type a message to send it on the current source. Commands:
  /source <id>                       switch the source you talk on
  /status <field>=<value> ...        change the status (<field>= clears it)
  /live <source> on|off              start or end a call
  /note <kind> [urgency] [thread=<job>] <text>
                                     a note from a job: kind tell, ask, call or hold
  /help, /quit
`

// chatCmd talks to the Front from the terminal, as the operator on one
// source at a time. Every turn is stored as items.
func chatCmd(ctx context.Context, args []string, in io.Reader, out io.Writer) error {
	fs := flag.NewFlagSet("chat", flag.ContinueOnError)
	db := dbFlag(fs)
	operatorID := fs.String("operator", "", "operator id (default: the first)")
	source := fs.String("source", "web_chat", "source to start on")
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
	sink := trace.NewDBSink(conn, nil)
	defer sink.Close()
	f, err := front.New(front.Config{Catalog: c, Persona: p, Operator: o, Sink: sink,
		Start: claude.Starter(claude.Config{Bare: c.Settings.Bare, MaxBudgetUSD: c.Settings.MaxBudgetUSD})})
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()

	ch := &chat{f: f, c: c, out: out, source: *source, status: front.Status{}}
	ch.printf("%s, talking to %s as %s on %s. /help for commands.\n", p.Name, o.CallAs, o.ID, *source)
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

type chat struct {
	f      *front.Front
	c      front.Catalog
	out    io.Writer
	source string
	status front.Status
	n      int
}

func (ch *chat) printf(format string, a ...any) { fmt.Fprintf(ch.out, format, a...) }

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
		ch.source = words[0]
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
	out, err := ch.f.Handle(ctx, in)
	if err != nil {
		return err
	}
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
	return nil
}
