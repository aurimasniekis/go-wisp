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
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/auth/rbac"
	"github.com/aurimasniekis/go-x/changefeed"
	"github.com/aurimasniekis/go-x/httpmw"
	"github.com/aurimasniekis/go-x/httpserver"
	"github.com/aurimasniekis/go-x/pubsub"
	"github.com/aurimasniekis/go-x/spa"

	"github.com/aurimasniekis/go-wisp/internal/api"
	"github.com/aurimasniekis/go-wisp/internal/appfiles"
	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/assistant"
	"github.com/aurimasniekis/go-wisp/internal/attachment"
	"github.com/aurimasniekis/go-wisp/internal/auditlog"
	"github.com/aurimasniekis/go-wisp/internal/claudeauth"
	"github.com/aurimasniekis/go-wisp/internal/config"
	"github.com/aurimasniekis/go-wisp/internal/feedback"
	"github.com/aurimasniekis/go-wisp/internal/iosapp"
	"github.com/aurimasniekis/go-wisp/internal/live"
	"github.com/aurimasniekis/go-wisp/internal/mcpcheck"
	"github.com/aurimasniekis/go-wisp/internal/playground"
	"github.com/aurimasniekis/go-wisp/internal/prompts"
	"github.com/aurimasniekis/go-wisp/internal/secrets"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/signin"
	"github.com/aurimasniekis/go-wisp/internal/talksort"
	"github.com/aurimasniekis/go-wisp/internal/terralink"
	"github.com/aurimasniekis/go-wisp/internal/trace"
	"github.com/aurimasniekis/go-wisp/internal/webchat"
	"github.com/aurimasniekis/go-wisp/ui"
)

// serveCmd runs the console: the API and the web UI (docs/console.md).
func serveCmd(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(out)
	dbPath := dbFlag(fs)
	addr := fs.String("addr", "127.0.0.1:8740", "address to listen on")
	dev := fs.Bool("dev", false, "development: listen on this machine only, and keep a key-encryption key next to the database")
	publicURL := fs.String("public-url", "", "the origin the console is served from (default http://<addr>); sign-in checks requests come from it")
	proxies := fs.String("trusted-proxies", os.Getenv(EnvTrustedProxies), "comma-separated CIDR ranges of the reverse proxies in front of the console: from these, the client's address is read from X-Forwarded-For (default: none) ("+EnvTrustedProxies+")")
	uiDir := fs.String("ui-dir", "", "serve the web UI from this directory instead of the embedded build")
	secretsDir := fs.String("secrets-dir", os.Getenv(EnvSecretsDir), "a folder of secret files, one per name (such as /run/secrets): ${NAME} reads the file NAME when no secret is stored ("+EnvSecretsDir+")")
	withTerralink := fs.Bool("terralink", false, "serve the Terralink Link, for managing the configuration with Terraform")
	withPlayground := fs.Bool("playground", true, "serve a playground for every operator, started with wisp, to try the assistant with real model calls")
	wf := workerFlags(fs)
	libDir := libDirFlag(fs)
	brainLimits := limitFlags(fs)
	metricsAddr := fs.String("metrics-addr", "", "also serve the Prometheus metrics on this address, without authentication (for a local scraper)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *dev && !loopbackAddr(*addr) {
		return errors.New("--dev listens on this machine only: use a 127.0.0.1 or [::1] address")
	}
	trusted, err := trustedProxies(*proxies)
	if err != nil {
		return err
	}
	if err := brainLimits(); err != nil {
		return err
	}
	if _, err := wf.limit(); err != nil {
		return err
	}
	if *publicURL == "" {
		*publicURL = "http://" + *addr
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if _, err := exec.LookPath("claude"); err != nil {
		log.Warn(claudeauth.MissingHost)
	}

	conn, err := openDBLog(ctx, *dbPath, log)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	if _, err := setup.Info(ctx, conn); err != nil {
		return err
	}
	// The iOS app's log has its own handle on the database, whose commits are
	// on disk when they return.
	appLog, err := applog.Open(ctx, conn, applog.Options{})
	if err != nil {
		return err
	}
	defer func() { _ = appLog.Close() }()
	if err := api.EnsureAppServerID(ctx, appLog.Durable()); err != nil {
		return err
	}

	bus := pubsub.New[changefeed.Change]()
	feed := changefeed.NewRecorder(bus)
	d := &api.Deps{DB: conn, Config: config.New(conn, feed, setup.Checker()), Prompts: prompts.New(conn, feed),
		Feedback: feedback.NewStore(conn, feed), AppLog: appLog, Bus: bus, Log: log, Version: version, Kinds: setup.Kinds}
	if up, err := setup.UpgradeBuiltins(ctx, d.Prompts, "setup"); err != nil {
		log.Warn("prompts: update the built-ins", "err", err)
	} else if len(up) > 0 {
		log.Info("prompts: built-in prompts updated", "prompts", up)
	}

	devKEK := ""
	if *dev {
		devKEK = filepath.Join(filepath.Dir(*dbPath), "dev.kek")
	}
	// Sign-in, secrets and API tokens all need the keyring.
	kek, err := secrets.LoadKEK(devKEK)
	if err != nil {
		return err
	}
	d.SecretFiles = secretFiles(*secretsDir, *dbPath).WithKEK(kek)
	kr, err := secrets.OpenKeyring(ctx, conn, kek)
	clear(kek)
	if err != nil {
		return err
	}
	d.Secrets = secrets.New(conn, kr, feed)
	lookup := lookupFrom(ctx, d.Secrets, d.SecretFiles)
	check := secretCheck(ctx, d.Secrets)
	access := secretAccess{lookup: lookup, check: check}
	if d.Audit, err = auditlog.Open(ctx, conn, kr.Sealer(secrets.PurposeAudit), log); err != nil {
		return err
	}
	// After the audit log, whose conversion keeps every other write waiting.
	defer keepAppLog(ctx, appLog, log)()
	if d.SignIn, err = signin.New(ctx, signin.Config{DB: conn, Keyring: kr, PublicURL: *publicURL, Prefix: api.Prefix + "/auth",
		Dev: *dev, SSO: ssoFrom(conn), Lookup: lookup, Log: log, Audit: d.Audit.Recorder()}); err != nil {
		return err
	}
	stores := setup.Stores{DB: conn, Config: d.Config, Prompts: d.Prompts}
	if err := completeSetup(ctx, stores, log); err != nil {
		return err
	}
	dataDir := filepath.Dir(*dbPath)
	if abs, err := filepath.Abs(*dbPath); err == nil {
		assistant.SetContainerOwner(abs)
	}
	if n, err := assistant.RemoveStaleContainers(ctx); errors.Is(err, context.DeadlineExceeded) {
		log.Warn("brain: docker does not answer, containers an earlier run left were not removed", "err", err)
	} else if err != nil {
		log.Debug("brain: stale containers", "err", err) // no docker: no brain either
	} else if n > 0 {
		log.Info("brain: removed containers an earlier run left", "count", n)
	}
	go warnUnenforcedLimits(ctx, log) // docker info may be slow: the start doesn't wait
	hl, metrics, err := newObs(dataDir, log)
	if err != nil {
		return err
	}
	d.Health = hl
	vp, err := newVoice(conn, dataDir, lookup, metrics, log)
	if err != nil {
		return err
	}
	d.Voice, d.Lines, d.Audio = vp.Holder, vp.Lines, vp.Audio
	if err := hl.Checker.Add(append(healthChecks(conn, dataDir, vp.Holder), appLogChecks(appLog)...)...); err != nil {
		return err
	}
	if d.Workers, err = openWorkers(ctx, wf, conn, dataDir, access, log); err != nil {
		return err
	}
	if d.Workers != nil {
		defer d.Workers.Close()
	}
	d.Attachments = attachment.New(filepath.Join(dataDir, "attachments"))
	d.AppFiles = appfiles.New(appLog, d.Attachments, appfiles.Options{Log: log, Known: knownOperator(conn)})
	if err := hl.Checker.Add(appFilesCheck(d.AppFiles)); err != nil {
		return err
	}
	// The live assistants answer operators on Telegram, when it is enabled.
	d.MCP = mcpcheck.New(mcpcheck.Config{DB: conn, Lookup: lookup, Log: log})
	liveItems := trace.NewDBSink(conn, log)
	defer liveItems.Close()
	if err := hostClaude(d, conn, lookup, check, log); err != nil {
		return err
	}
	d.Chats = map[string]*webchat.Gateway{webchat.Source: webchat.New("web"), webchat.APISource: webchat.New("api")}
	// Before anything can be delivered: what went to the web chat earlier.
	if err := live.Restore(ctx, conn, d.Chats[webchat.Source], log); err != nil {
		log.Warn("web chat", "err", err)
	}
	d.IOSApp = iosapp.New(iosapp.Config{DB: conn, App: appLog, Files: d.AppFiles, Voice: vp.Holder, Workers: appWorkers(d.Workers), Flush: liveItems.Flush, Log: log,
		Sorter: talksort.Claude(assistant.HostAuth(lookup, check, false))})
	tg, lm, stopTelegram := startTelegram(ctx, access, telegramParts{DB: conn, DataDir: dataDir, LibDir: *libDir,
		Keyring: kr, Voice: vp.Holder, Workers: brainWorkers(d.Workers), Files: d.Attachments, Items: metrics.Items(liveItems), Flush: liveItems.Flush, Unwritten: liveItems.Unwritten, ServiceTools: serviceTools(d.MCP), Bus: bus, Memory: d.Memory, Chats: d.Chats, App: d.IOSApp, Log: log})
	defer stopTelegram()
	d.Telegram, d.Live = tg, lm
	if err := hl.Checker.Add(telegramCheck(tg), assistantsCheck(lm), followCheck(d.IOSApp), innerCheck(d.IOSApp), sortCheck(d.IOSApp), mcpCheck(d.MCP), ssoCheck(d.SignIn)); err != nil {
		return err
	}
	go keepMCP(ctx, d.MCP, bus, log)
	go keepVoice(ctx, vp.Holder, bus, log)
	go hl.Run(ctx, 15*time.Second)

	go d.SignIn.Purge(ctx, 10*time.Minute)
	go d.SignIn.FollowAccounts(ctx, 2*time.Second)
	go keepSignIn(ctx, d.SignIn, bus, log)
	go keepConversations(ctx, conn, d.Workers, d.Attachments, d.AppFiles, d.Audit, log)
	go keepMemory(ctx, conn, d.Memory, log)
	if n, err := d.SignIn.Accounts.Count(ctx); err == nil && n == 0 {
		log.Warn("there is no account yet: add one with wisp account add <username>")
	}

	if *withPlayground {
		items := trace.NewDBSink(conn, log)
		defer items.Close()
		d.Playground = playground.New(access.playground(playground.Config{DB: conn, Items: items, Attachments: d.Attachments, Voice: vp.Holder,
			Workers: brainWorkers(d.Workers), Memory: d.Memory, Log: log}))
		defer func() { _ = d.Playground.Close() }()
		go keepPlaygrounds(ctx, d.Playground, bus, log)
	}
	apiHandler, _ := api.Handler(d)
	site, err := webUI(*uiDir)
	if err != nil {
		return err
	}
	mux := http.NewServeMux()
	mux.Handle(api.Prefix+"/auth/", d.SignIn.Handler())
	mux.Handle(api.Prefix+"/", apiHandler)
	// Probes answer without sign-in and say only whether the server is up.
	mux.Handle("GET /healthz", hl.Checker.Liveness())
	mux.Handle("GET /readyz", hl.Checker.Readiness())
	// Prometheus scrapes with an API token holding metrics:read.
	mux.Handle("GET /metrics", d.SignIn.TokensOnly(func(*http.Request) rbac.Permission {
		return rbac.Permission{Object: "metrics", Action: "read"}
	})(metrics.Handler()))
	mux.Handle("/", site)
	if *withTerralink {
		f, err := terralink.New(terralink.Stores{Config: d.Config, Prompts: d.Prompts, Secrets: d.Secrets, Kinds: setup.Kinds, Actor: api.Actor})
		if err != nil {
			return err
		}
		guard := d.SignIn.TokensOnly(signin.AreaPermission(api.Prefix))
		audited := d.Audit.Middleware("terralink", api.Prefix+"/terralink")
		tl, err := terralink.Handler(f, api.Prefix, func(h http.Handler) http.Handler { return guard(audited(h)) })
		if err != nil {
			return err
		}
		mux.Handle(api.Prefix+"/terralink/", tl)
		mux.Handle(api.Prefix+"/.well-known/terralink", tl)
		log.Info("terralink link enabled", "link", terralink.ID, "version", f.Version(), "digest", f.Digest())
	}
	h := consoleMiddleware(log, trusted)(metrics.HTTPMiddleware(mux))

	var g httpserver.Group
	g.Logger = log
	g.Add("console", httpserver.New(h, httpserver.Config{Addr: *addr, Logger: log}))
	if *metricsAddr != "" {
		g.Add("metrics", httpserver.New(metrics.Handler(), httpserver.Config{Addr: *metricsAddr, Logger: log}))
	}
	if err := g.Listen(ctx); err != nil {
		return err
	}
	hl.Checker.MarkReady()
	metrics.SetReady(true)
	go func() {
		<-ctx.Done()
		hl.Checker.MarkStopping()
		metrics.SetReady(false)
	}()
	fmt.Fprintf(out, "wisp console on http://%s (sign in at %s; API clients send an API token)\n", g.Addr("console"), *publicURL)
	return g.Run(ctx)
}

// EnvTrustedProxies is the default of serve's --trusted-proxies.
const EnvTrustedProxies = "WISP_TRUSTED_PROXIES"

// trustedProxies parses the comma-separated ranges of the trusted reverse
// proxies; a single address counts as its own range.
func trustedProxies(list string) ([]netip.Prefix, error) {
	ps, err := httpmw.ParsePrefixes(strings.Split(list, ",")...)
	if err != nil {
		return nil, fmt.Errorf("--trusted-proxies (%s): %w", EnvTrustedProxies, err)
	}
	return ps, nil
}

// consoleMiddleware wraps the console's routes. It resolves the client's
// address first, for the access log, sign-in and the audit log: the TCP
// peer, or what X-Forwarded-For says when the peer is a trusted proxy.
func consoleMiddleware(log *slog.Logger, trusted []netip.Prefix) func(http.Handler) http.Handler {
	return httpmw.Chain(
		httpmw.RequestID(httpmw.RequestIDConfig{}),
		httpmw.Resolver{Trusted: trusted}.Middleware,
		httpmw.AccessLog(httpmw.AccessLogConfig{Logger: log}),
		httpmw.Recover(log, httpmw.Problem),
		httpmw.SecurityHeaders(httpmw.SecurityConfig{CSP: csp}),
		httpmw.NoStore(api.Prefix+"/"),
		// Uploads have their own limit (internal/api/limits.go).
		api.LimitBodies(1<<20),
	)
}

// uiCSP is the web UI's policy, as go-spaceman's: scripts only from the
// build (and WebAssembly, for the terminal's ghostty-web), and inline
// styles, which Mantine sets on elements.
const uiCSP = "default-src 'self'; script-src 'self' 'wasm-unsafe-eval'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; " +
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
// before the first message, and marks them changed after a configuration
// change (once the changes settle for a moment); clearing picks it up.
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
			m.Changed("the setup changed")
		}
	}
}

// serviceTools returns the MCP servers' tool names as their last check
// found them, for the brain's advisor.
func serviceTools(c *mcpcheck.Checker) func() map[string][]string {
	return func() map[string][]string {
		out := map[string][]string{}
		for _, r := range c.Status() {
			if len(r.Tools) > 0 {
				out[r.Name] = r.Tools
			}
		}
		return out
	}
}
