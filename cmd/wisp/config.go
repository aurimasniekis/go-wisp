package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/aurimasniekis/go-x/apperr"

	"github.com/aurimasniekis/go-wisp/internal/config"
	"github.com/aurimasniekis/go-wisp/internal/setup"
)

const configUsage = `wisp config: read and change the stored setup, one resource at a time.

Usage:
  wisp config kinds                     list the kinds
  wisp config list [kind]               list resources: kind, id, revision, when, by whom
  wisp config get <kind> <id>           print a resource's document as JSON
  wisp config put <kind> <id> [-f file] create or replace one from a JSON document (stdin without -f)
  wisp config delete <kind> <id>        delete one

Writes are checked like the console's and recorded as by "cli". A running
wisp serve picks them up when it restarts.
`

func configCmd(ctx context.Context, args []string, in io.Reader, out io.Writer) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		_, err := fmt.Fprint(out, configUsage)
		return err
	}
	fs := flag.NewFlagSet("config "+args[0], flag.ContinueOnError)
	fs.SetOutput(out)
	dbPath := dbFlag(fs)
	file := fs.String("f", "", "the JSON document (put); - or none reads stdin")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	rest := fs.Args()
	if args[0] == "kinds" {
		_, err := fmt.Fprintln(out, strings.Join(setup.Kinds, "\n"))
		return err
	}
	need := map[string]int{"list": -1, "get": 2, "put": 2, "delete": 2}[args[0]]
	switch {
	case need == 0:
		return fmt.Errorf("unknown config command %q\n\n%s", args[0], configUsage)
	case need > 0 && len(rest) != need, need < 0 && len(rest) > 1:
		return errors.New(strings.TrimSpace(configUsage))
	}
	if len(rest) > 0 && !slices.Contains(setup.Kinds, rest[0]) {
		return fmt.Errorf("unknown kind %q: one of %s", rest[0], strings.Join(setup.Kinds, ", "))
	}
	conn, err := openDB(ctx, *dbPath)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	st := setup.NewStores(conn).Config
	switch args[0] {
	case "list":
		kinds := setup.Kinds
		if len(rest) == 1 {
			kinds = rest[:1]
		}
		for _, k := range kinds {
			rs, err := st.List(ctx, k)
			if err != nil {
				return err
			}
			for _, r := range rs {
				fmt.Fprintf(out, "%-13s %-24s r%-3d %s  %s\n", r.Kind, r.ID, r.Revision, r.UpdatedAt.Local().Format("2006-01-02 15:04"), r.UpdatedBy)
			}
		}
		return nil
	case "get":
		r, err := st.Get(ctx, rest[0], rest[1])
		if err != nil {
			return err
		}
		var b bytes.Buffer
		if err := json.Indent(&b, r.Doc, "", "  "); err != nil {
			return err
		}
		_, err = fmt.Fprintln(out, b.String())
		return err
	case "put":
		var doc []byte
		if *file == "" || *file == "-" {
			doc, err = io.ReadAll(in)
		} else {
			doc, err = os.ReadFile(*file) //nolint:gosec // the operator names the file
		}
		if err != nil {
			return err
		}
		if !json.Valid(doc) {
			return errors.New("the document is not valid JSON")
		}
		w := config.Write{Kind: rest[0], ID: rest[1], Doc: doc}
		switch cur, err := st.Get(ctx, rest[0], rest[1]); {
		case err == nil:
			w.Position, w.IfMatch = cur.Position, cur.Revision
		case apperr.CodeOf(err) == apperr.CodeNotFound:
			all, err := st.List(ctx, rest[0])
			if err != nil {
				return err
			}
			w.Create, w.Position = true, len(all)+1
		default:
			return err
		}
		got, err := st.Apply(ctx, "cli", w)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(out, "%s %s: revision %d\n", rest[0], rest[1], got[0].Revision)
		return err
	default: // delete
		cur, err := st.Get(ctx, rest[0], rest[1])
		if err != nil {
			return err
		}
		if _, err := st.Apply(ctx, "cli", config.Write{Kind: rest[0], ID: rest[1], Delete: true, IfMatch: cur.Revision}); err != nil {
			return err
		}
		_, err = fmt.Fprintf(out, "deleted %s %s\n", rest[0], rest[1])
		return err
	}
}
