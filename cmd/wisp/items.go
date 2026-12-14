package main

import (
	"context"
	"encoding/json"
	"flag"
	"io"

	"github.com/aurimasniekis/go-wisp/internal/trace"
)

// itemsCmd prints stored items as JSON lines, oldest first.
func itemsCmd(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("items", flag.ContinueOnError)
	db := dbFlag(fs)
	q := trace.Query{}
	fs.StringVar(&q.Trace, "operator", "", "only this operator's items")
	fs.StringVar(&q.After, "after", "", "only items after this item id")
	fs.IntVar(&q.Limit, "limit", 100, "the most items to print")
	if err := fs.Parse(args); err != nil {
		return err
	}
	conn, err := openDB(ctx, *db)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	items, err := trace.List(ctx, conn, q)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(out)
	for _, it := range items {
		if err := enc.Encode(it); err != nil {
			return err
		}
	}
	return nil
}
