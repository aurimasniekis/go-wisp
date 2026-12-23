package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"

	"github.com/aurimasniekis/go-wisp/internal/setup"
)

// setupCmd stores a setup file: only into an empty database (seed), or
// replacing what is stored (import).
func setupCmd(ctx context.Context, args []string, out io.Writer, replace bool) error {
	name := "seed"
	if replace {
		name = "import"
	}
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	db := dbFlag(fs)
	path := fs.String("setup", "wisp.setup.yaml", "setup YAML file (see wisp.setup.example.yaml)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	d, err := setup.ReadFile(*path)
	if err != nil {
		return err
	}
	conn, err := openDB(ctx, *db)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	if replace {
		if err := setup.Save(ctx, setup.NewStores(conn), d, *path); err != nil {
			return err
		}
		_, err = fmt.Fprintf(out, "imported %s into %s\n", *path, *db)
		return err
	}
	seeded, err := setup.Seed(ctx, setup.NewStores(conn), d, *path)
	if err != nil {
		return err
	}
	if !seeded {
		info, err := setup.Info(ctx, conn)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(out, "%s already has a setup (from %s, %s); nothing changed. Use wisp import to replace it.\n",
			*db, info.From, info.At.Format("2006-01-02 15:04"))
		return err
	}
	_, err = fmt.Fprintf(out, "seeded %s from %s\n", *db, *path)
	return err
}

// completeSetup gives a setup that an older wisp stored what it lacks, at each
// start of wisp serve and before the assistants.
func completeSetup(ctx context.Context, st setup.Stores, log *slog.Logger) error {
	if err := setup.FillSettings(ctx, st); err != nil {
		return err
	}
	if added, err := setup.AddAppSources(ctx, st); err != nil {
		log.Warn("setup: the iOS app can't send yet; the next start tries again", "err", err)
	} else if added {
		log.Info("setup: the iOS app's sources were added")
	}
	return nil
}
