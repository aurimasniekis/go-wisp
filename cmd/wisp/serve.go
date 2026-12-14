package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/changefeed"
	"github.com/aurimasniekis/go-x/httpmw"
	"github.com/aurimasniekis/go-x/httpserver"
	"github.com/aurimasniekis/go-x/pubsub"
	"github.com/aurimasniekis/go-x/spa"

	"github.com/aurimasniekis/go-wisp/internal/api"
	"github.com/aurimasniekis/go-wisp/internal/config"
	"github.com/aurimasniekis/go-wisp/internal/feedback"
	"github.com/aurimasniekis/go-wisp/internal/playground"
	"github.com/aurimasniekis/go-wisp/internal/prompts"
	"github.com/aurimasniekis/go-wisp/internal/secrets"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/terralink"
	"github.com/aurimasniekis/go-wisp/internal/trace"
	"github.com/aurimasniekis/go-wisp/ui"
)

// EnvAPIToken is the API token clients send as a bearer token.
const EnvAPIToken = "WISP_API_TOKEN" //nolint:gosec // the variable's name, not a credential

// serveCmd runs the console: the API and the web UI (docs/console.md).
func serveCmd(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(out)
	dbPath := dbFlag(fs)
	addr := fs.String("addr", "127.0.0.1:8740", "address to listen on")
	dev := fs.Bool("dev", false, "development: requests from this machine need no token, and a key-encryption key is kept next to the database")
	uiDir := fs.String("ui-dir", "", "serve the web UI from this directory instead of the embedded build")
	withTerralink := fs.Bool("terralink", false, "serve the Terralink Link, for managing the configuration with Terraform")
	withPlayground := fs.Bool("playground", true, "serve the playground, which runs operators' assistants on demand (real model calls)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	token := os.Getenv(EnvAPIToken)
	switch {
	case token == "" && !*dev:
		return fmt.Errorf("set %s (at least 32 characters) for API clients, or run with --dev on this machine", EnvAPIToken)
	case token != "" && len(token) < 32:
		return fmt.Errorf("%s is shorter than 32 characters", EnvAPIToken)
	case *dev && !loopbackAddr(*addr):
		return errors.New("--dev listens on this machine only: use a 127.0.0.1 or [::1] address")
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))

	conn, err := openDB(ctx, *dbPath)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	if _, err := setup.Info(ctx, conn); err != nil {
		return err
	}

	bus := pubsub.New[changefeed.Change]()
	feed := changefeed.NewRecorder(bus)
	d := &api.Deps{DB: conn, Config: config.New(conn, feed, setup.Checker()), Prompts: prompts.New(conn, feed),
		Feedback: feedback.NewStore(conn, feed), Bus: bus, Log: log, Version: version, Token: token, Dev: *dev, Kinds: setup.Kinds}

	devKEK := ""
	if *dev {
		devKEK = filepath.Join(filepath.Dir(*dbPath), "dev.kek")
	}
	if kek, err := secrets.LoadKEK(devKEK); err != nil {
		log.Warn("secrets are off", "why", err)
	} else {
		kr, err := secrets.OpenKeyring(ctx, conn, kek)
		clear(kek)
		if err != nil {
			return err
		}
		d.Secrets = secrets.New(conn, kr, feed)
	}

	if *withPlayground {
		items := trace.NewDBSink(conn, log)
		defer items.Close()
		d.Playground = playground.New(playground.Config{DB: conn, Items: items, Lookup: lookupFrom(ctx, d.Secrets), Log: log})
		defer func() { _ = d.Playground.Close() }()
		go keepPlaygrounds(ctx, d.Playground, bus, log)
	}
	apiHandler, _ := api.Handler(d)
	site, err := webUI(*uiDir)
	if err != nil {
		return err
	}
	mux := http.NewServeMux()
	mux.Handle(api.Prefix+"/", apiHandler)
	mux.Handle("/", site)
	if *withTerralink {
		f, err := terralink.New(terralink.Stores{Config: d.Config, Prompts: d.Prompts, Secrets: d.Secrets, Kinds: setup.Kinds, Actor: api.Actor})
		if err != nil {
			return err
		}
		tl, err := terralink.Handler(f, api.Prefix, d.Authenticate)
		if err != nil {
			return err
		}
		mux.Handle(api.Prefix+"/terralink/", tl)
		mux.Handle(api.Prefix+"/.well-known/terralink", tl)
		log.Info("terralink link enabled", "link", terralink.ID, "version", f.Version(), "digest", f.Digest())
	}
	h := httpmw.Chain(
		httpmw.RequestID(httpmw.RequestIDConfig{}),
		httpmw.AccessLog(httpmw.AccessLogConfig{Logger: log}),
		httpmw.Recover(log, httpmw.Problem),
		httpmw.SecurityHeaders(httpmw.SecurityConfig{CSP: csp}),
		httpmw.NoStore(api.Prefix+"/"),
		httpmw.LimitBody(1<<20, httpmw.Problem),
	)(mux)

	var g httpserver.Group
	g.Logger = log
	g.Add("console", httpserver.New(h, httpserver.Config{Addr: *addr, Logger: log}))
	if err := g.Listen(ctx); err != nil {
		return err
	}
	how := "API clients send " + EnvAPIToken
	if *dev {
		how = "development mode: no token needed from this machine"
	}
	fmt.Fprintf(out, "wisp console on http://%s (%s)\n", g.Addr("console"), how)
	return g.Run(ctx)
}

// uiCSP is the web UI's policy, as go-spaceman's: scripts only from the
// build, and inline styles, which Mantine sets on elements.
const uiCSP = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; " +
	"font-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'; object-src 'none'"

func csp(r *http.Request, _ string) string {
	if strings.HasPrefix(r.URL.Path, api.Prefix+"/") {
		return "default-src 'none'; frame-ancestors 'none'"
	}
	return uiCSP
}

func loopbackAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	return host == "localhost" || (ip != nil && ip.IsLoopback())
}

// webUI serves the built web UI, or a page saying how to build it.
func webUI(dir string) (http.Handler, error) {
	files, ok := ui.Dist()
	if dir != "" {
		root, err := os.OpenRoot(dir)
		if err != nil {
			return nil, err
		}
		files, ok = root.FS(), true
	}
	notBuilt := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, "The web UI is not in this build: run make ui and build with -tags embedui, or pass --ui-dir ui/dist.\n")
	})
	if !ok {
		return notBuilt, nil
	}
	return spa.New(files, spa.WithAPIPrefix("/api/"), spa.WithImmutablePrefix("/assets/"), spa.WithETag(),
		spa.WithNotBuilt(notBuilt))
}

// keepPlaygrounds starts every operator's playground, so the page is ready
// before the first message, and rebuilds them after a configuration change
// (once the changes settle for a moment).
func keepPlaygrounds(ctx context.Context, m *playground.Manager, bus *pubsub.Bus[changefeed.Change], log *slog.Logger) {
	sub := bus.Subscribe(64)
	defer sub.Close()
	if err := m.StartAll(ctx); err != nil {
		log.Warn("playground: start", "err", err)
	}
	var settle <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case c := <-sub.C():
			if playground.Affects(c, setup.Kinds) {
				settle = time.After(2 * time.Second)
			}
		case <-settle:
			settle = nil
			if err := m.Reload(ctx, "the configuration changed"); err != nil {
				log.Warn("playground: reload", "err", err)
			}
		}
	}
}
