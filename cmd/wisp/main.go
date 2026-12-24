// Command wisp is the Wisp server. For now it has the Front's setup commands
// and a chat loop for trying the Front by hand.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/aurimasniekis/go-wisp/internal/secrets"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/migrations"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

const usage = `wisp: the Wisp server.

Usage:
  wisp version                 print the version
  wisp seed   [flags]          store a setup file in an empty database
  wisp import [flags]          replace the stored setup with a setup file
  wisp config <command>        read and change the stored setup, one resource at a time
  wisp chat   [flags]          talk to the Front from the terminal
  wisp items  [flags]          print the stored items as JSON lines
  wisp serve  [flags]          run the console: the API and the web UI
  wisp account <command>       console accounts: add the first one here
  wisp feedback <command>      read and resolve operators' feedback
  wisp telegram <command>      the Telegram libraries and the account's login
  wisp openapi                 print the API's OpenAPI description

Run "wisp <command> -h" for a command's flags.
`

func main() {
	// SIGTERM too (kill, launchd, a container stop): shutting down removes
	// the brain containers this wisp started.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:], os.Stdin, os.Stdout)
	stop()
	if errors.Is(err, flag.ErrHelp) {
		return
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "wisp:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, in io.Reader, out io.Writer) error {
	// Before anything is started: no child of wisp gets the key-encryption
	// key's variables.
	defer secrets.HoldKEKEnv()()
	if len(args) == 0 {
		_, err := fmt.Fprintf(out, "wisp %s\n", version)
		return err
	}
	switch args[0] {
	case "version", "-v", "--version":
		_, err := fmt.Fprintf(out, "wisp %s\n", version)
		return err
	case "seed":
		return setupCmd(ctx, args[1:], out, false)
	case "import":
		return setupCmd(ctx, args[1:], out, true)
	case "serve":
		return serveCmd(ctx, args[1:], out)
	case "openapi":
		return openapiCmd(out)
	case "config":
		return configCmd(ctx, args[1:], in, out)
	case "feedback":
		return feedbackCmd(ctx, args[1:], out)
	case "account":
		return accountCmd(ctx, args[1:], in, out)
	case "chat":
		return chatCmd(ctx, args[1:], in, out)
	case "items":
		return itemsCmd(ctx, args[1:], out)
	case "telegram":
		return telegramCmd(ctx, args[1:], in, out)
	case "hook": // run by workers' Claude Code, not by hand
		return hookCmd(ctx, args[1:], in, out)
	case "help", "-h", "--help":
		_, err := fmt.Fprint(out, usage)
		return err
	}
	return fmt.Errorf("unknown command %q\n\n%s", args[0], usage)
}

// dbFlag adds --db, defaulting to $WISP_DB or data/wisp.db.
func dbFlag(fs *flag.FlagSet) *string {
	def := os.Getenv("WISP_DB")
	if def == "" {
		def = "data/wisp.db"
	}
	return fs.String("db", def, "SQLite database file ($WISP_DB)")
}

func openDB(ctx context.Context, path string) (*store.DB, error) {
	return openDBLog(ctx, path, slog.New(slog.DiscardHandler))
}

// openDBLog is openDB with a log of the migrations it applies.
func openDBLog(ctx context.Context, path string, log *slog.Logger) (*store.DB, error) {
	return store.Open(ctx, store.Options{Path: path, Migrations: migrations.Main(), Extra: migrations.Go(), Log: log})
}
