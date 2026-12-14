package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/aurimasniekis/go-wisp/internal/api"
	"github.com/aurimasniekis/go-wisp/internal/conversation"
	"github.com/aurimasniekis/go-wisp/internal/feedback"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

// openapiCmd prints the API's OpenAPI description (api/openapi.json).
func openapiCmd(out io.Writer) error {
	b, err := json.MarshalIndent(api.Describe("dev").OpenAPI(), "", "  ")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "%s\n", b)
	return err
}

const feedbackUsage = `Usage:
  wisp feedback list [--all] [--state S]   comments, newest first (unresolved ones by default)
  wisp feedback show <id>                   a comment with its conversation, as Markdown
  wisp feedback resolve <id> <note>         mark a comment resolved, saying what changed
  wisp feedback ack <id>                    mark a comment acknowledged
`

// feedbackCmd reads and resolves operators' feedback, to improve the prompts.
func feedbackCmd(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 {
		_, err := fmt.Fprint(out, feedbackUsage)
		return err
	}
	fs := flag.NewFlagSet("feedback "+args[0], flag.ContinueOnError)
	fs.SetOutput(out)
	dbPath := dbFlag(fs)
	all := fs.Bool("all", false, "list every comment, resolved ones too")
	state := fs.String("state", "", "list comments in this state")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	conn, err := openDB(ctx, *dbPath)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	st := feedback.NewStore(conn, nil)
	rest := fs.Args()
	switch args[0] {
	case "list":
		q := feedback.Query{State: *state, Unresolved: !*all && *state == "", Limit: 500}
		fbs, err := st.List(ctx, q)
		if err != nil {
			return err
		}
		for _, f := range fbs {
			fmt.Fprintf(out, "%s  %-12s %-4s %s  %s\n", f.ID, f.State, f.Rating, f.Conversation, oneLine(f.Body, 80))
		}
		return nil
	case "show":
		if len(rest) != 1 {
			return errors.New("wisp feedback show <id>")
		}
		return showFeedback(ctx, conn, st, rest[0], out)
	case "resolve", "ack":
		if len(rest) < 1 || (args[0] == "resolve" && len(rest) < 2) {
			return errors.New(strings.TrimSpace(feedbackUsage))
		}
		f, err := st.Get(ctx, rest[0])
		if err != nil {
			return err
		}
		next, note := feedback.Acknowledged, ""
		if args[0] == "resolve" {
			next, note = feedback.Resolved, strings.Join(rest[1:], " ")
		}
		c := feedback.Change{State: &next}
		if note != "" {
			c.Resolution = &note
		}
		if _, err := st.Update(ctx, f.ID, f.Revision, c); err != nil {
			return err
		}
		_, err = fmt.Fprintf(out, "%s is %s\n", f.ID, next)
		return err
	}
	return fmt.Errorf("unknown feedback command %q\n\n%s", args[0], feedbackUsage)
}

func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

// showFeedback prints a comment, its replies and the conversation it is
// about, item by item, for reading before changing a prompt.
func showFeedback(ctx context.Context, conn *store.DB, st *feedback.Store, id string, out io.Writer) error {
	f, err := st.Get(ctx, id)
	if err != nil {
		return err
	}
	c, err := conversation.Get(ctx, conn, f.Conversation)
	if err != nil {
		return err
	}
	replies, err := st.Replies(ctx, f.ID)
	if err != nil {
		return err
	}
	w := func(format string, a ...any) { fmt.Fprintf(out, format, a...) }
	w("# Feedback %s (%s)\n\n", f.ID, f.State)
	w("- By %s at %s", f.Author, f.CreatedAt.Format("2006-01-02 15:04"))
	if f.Rating != "" {
		w(", rated **%s**", f.Rating)
	}
	if len(f.Labels) > 0 {
		w(", labels: %s", strings.Join(f.Labels, ", "))
	}
	w("\n")
	if f.Item != "" {
		w("- About item %s\n", f.Item)
	}
	if f.Body != "" {
		w("\n%s\n", quote(f.Body))
	}
	for _, r := range replies {
		w("\n**Reply** by %s:\n\n%s\n", r.Author, quote(r.Body))
	}
	if f.Resolution != "" {
		w("\n**Resolution:** %s\n", f.Resolution)
	}
	w("\n## Conversation %s\n\n- %s on %s, started %s; %d turns, %d brain sessions, $%.4f, %d problems\n\n",
		c.ID, c.Origin, or(c.Source, "no source"), c.StartedAt.Format("2006-01-02 15:04"), c.Summary.Turns, c.Summary.Sessions,
		c.Summary.CostUSD, c.Summary.Problems)
	items, err := trace.List(ctx, conn, trace.Query{Conversation: c.ID, Limit: 2000})
	if err != nil {
		return err
	}
	for _, it := range items {
		mark := ""
		if it.ID == f.Item {
			mark = " ← the feedback is about this"
		}
		w("### %s %s%s\n\n", it.TS.Format("15:04:05"), it.Type, mark)
		if it.Thread != "" {
			w("thread %s\n\n", it.Thread)
		}
		if raw, ok := it.Data.(json.RawMessage); ok && len(raw) > 2 {
			var pretty any
			if json.Unmarshal(raw, &pretty) == nil {
				b, _ := json.MarshalIndent(pretty, "", "  ")
				w("```json\n%s\n```\n\n", b)
			}
		}
	}
	return nil
}

func quote(s string) string {
	return "> " + strings.ReplaceAll(strings.TrimSpace(s), "\n", "\n> ")
}

func or(s, def string) string {
	if s == "" {
		return def
	}
	return s
}
