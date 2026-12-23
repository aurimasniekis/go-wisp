package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aurimasniekis/go-x/changefeed"
	"github.com/aurimasniekis/go-x/health"
	"github.com/aurimasniekis/go-x/keyring"
	"github.com/aurimasniekis/go-x/pubsub"
	"golang.org/x/term"

	"github.com/aurimasniekis/go-wisp/internal/assistant"
	"github.com/aurimasniekis/go-wisp/internal/attachment"
	"github.com/aurimasniekis/go-wisp/internal/brain"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/iosapp"
	"github.com/aurimasniekis/go-wisp/internal/live"
	"github.com/aurimasniekis/go-wisp/internal/memory"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/playground"
	"github.com/aurimasniekis/go-wisp/internal/secrets"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/telegram"
	"github.com/aurimasniekis/go-wisp/internal/telegram/libs"
	"github.com/aurimasniekis/go-wisp/internal/telegram/td"
	"github.com/aurimasniekis/go-wisp/internal/trace"
	"github.com/aurimasniekis/go-wisp/internal/voice"
	"github.com/aurimasniekis/go-wisp/internal/webchat"
)

const telegramUsage = `wisp telegram: the Telegram gateway (docs/gateways.md).

Usage:
  wisp telegram libs install   download the pinned TDLib and NTgCalls for this platform
  wisp telegram libs status    show the libraries found
  wisp telegram login          log the account in from the terminal (when wisp serve
                               is not running; the console's Telegram page does it too)

Flags: --db (as wisp serve), --lib-dir (default <data>/lib, or $WISP_LIB_DIR).
`

// telegramCmd installs the libraries and logs the account in.
func telegramCmd(ctx context.Context, args []string, in io.Reader, out io.Writer) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		_, err := fmt.Fprint(out, telegramUsage)
		return err
	}
	sub, rest := args[0], args[1:]
	if sub == "libs" {
		if len(rest) == 0 {
			return fmt.Errorf("wisp telegram libs: install or status\n\n%s", telegramUsage)
		}
		sub, rest = "libs "+rest[0], rest[1:]
	}
	fs := flag.NewFlagSet("telegram "+sub, flag.ContinueOnError)
	fs.SetOutput(out)
	dbPath := dbFlag(fs)
	libDir := libDirFlag(fs)
	if err := fs.Parse(rest); err != nil {
		return err
	}
	dir := *libDir
	if dir == "" {
		dir = libs.DefaultDir(filepath.Dir(*dbPath))
	}
	switch sub {
	case "libs install":
		fmt.Fprintf(out, "installing TDLib %s and NTgCalls %s in %s…\n", libs.TDLibVersion, libs.NTgCallsVersion, dir)
		p, err := libs.Install(ctx, dir, nil)
		if err != nil {
			return err
		}
		return printLibs(out, p)
	case "libs status":
		p, err := libs.Find(dir)
		if err != nil {
			return err
		}
		return printLibs(out, p)
	case "login":
		return telegramLogin(ctx, *dbPath, dir, in, out)
	}
	return fmt.Errorf("unknown command %q\n\n%s", sub, telegramUsage)
}

func libDirFlag(fs *flag.FlagSet) *string {
	return fs.String("lib-dir", os.Getenv("WISP_LIB_DIR"), "the Telegram libraries' directory ($WISP_LIB_DIR; default <data>/lib)")
}

func printLibs(out io.Writer, p libs.Paths) error {
	calls := p.NTgCalls
	if calls == "" {
		calls = "none for this platform: calls are off"
	}
	_, err := fmt.Fprintf(out, "tdjson:   %s\nntgcalls: %s\n", p.TDJSON, calls)
	return err
}

// telegramLogin logs the account in from the terminal: wisp serve must not
// be running, as TDLib's database is one process's at a time.
func telegramLogin(ctx context.Context, dbPath, libDir string, in io.Reader, out io.Writer) error {
	conn, err := openDB(ctx, dbPath)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	kr, files, err := openKeyring(ctx, conn, dbPath, secretFiles(os.Getenv(EnvSecretsDir), dbPath))
	if err != nil {
		return err
	}
	sec := secrets.New(conn, kr, nil)
	svc := telegram.NewService(telegramConfig(conn, filepath.Dir(dbPath), libDir, lookupFrom(ctx, sec, files), kr, nil, nil,
		slog.New(slog.DiscardHandler)))
	if err := svc.Start(ctx); err != nil {
		return err
	}
	defer svc.Close()
	lines := bufio.NewReader(in)
	ask := func(prompt string, secret bool) (string, error) {
		fmt.Fprint(out, prompt)
		if f, ok := in.(*os.File); ok && secret && term.IsTerminal(int(f.Fd())) {
			b, err := term.ReadPassword(int(f.Fd()))
			fmt.Fprintln(out)
			return string(b), err
		}
		s, err := lines.ReadString('\n')
		if err != nil && s == "" {
			return "", err
		}
		return strings.TrimSpace(s), nil
	}
	last := ""
	for {
		st := svc.Status()
		if st.State != last {
			last = st.State
			var err error
			switch st.State {
			case telegram.StateOff, telegram.StateNotConfigured, telegram.StateNoLibraries, telegram.StateFailed, telegram.StateUnsupported:
				return fmt.Errorf("telegram is %s: %s", st.State, st.Hint)
			case telegram.StatePhone:
				var phone string
				if phone, err = ask("Phone number (with the country code): ", false); err == nil {
					err = svc.Phone(ctx, phone)
				}
			case telegram.StateCode:
				var code string
				if code, err = ask("The code Telegram sent: ", false); err == nil {
					err = svc.Code(ctx, code)
				}
			case telegram.StatePassword:
				hint := ""
				if st.Hint != "" {
					hint = " (hint: " + st.Hint + ")"
				}
				var pw string
				if pw, err = ask("Two-step password"+hint+": ", true); err == nil {
					err = svc.Password(ctx, pw)
				}
			case telegram.StateReady:
				if st.Me != nil {
					fmt.Fprintf(out, "logged in as %s (id %d)\n", st.Me.Name, st.Me.ID)
				} else {
					fmt.Fprintln(out, "logged in")
				}
				return nil
			}
			if err != nil {
				if errors.Is(err, io.EOF) {
					return errors.New("the login was not finished")
				}
				fmt.Fprintln(out, "telegram:", err)
				last = "" // ask again
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// openKeyring opens the keyring as serve does, with the dev key-encryption
// key next to the database when there is one. It returns files knowing that
// key, so that they never give it.
func openKeyring(ctx context.Context, conn *store.DB, dbPath string, files secrets.Files) (*keyring.Keyring, secrets.Files, error) {
	kek, err := secrets.LoadKEK(devKEK(dbPath))
	if err != nil {
		return nil, files, err
	}
	defer clear(kek)
	kr, err := secrets.OpenKeyring(ctx, conn, kek)
	return kr, files.WithKEK(kek), err
}

// telegramConfig is the Telegram service's configuration over the stored
// setup.
func telegramConfig(conn *store.DB, dataDir, libDir string, lookup assistant.Lookup, kr *keyring.Keyring, a telegram.Assistants,
	vh *voice.Holder, log *slog.Logger) telegram.ServiceConfig {
	aad := []byte("telegram:database-key")
	if a == nil {
		a = noAssistants{}
	}
	return telegram.ServiceConfig{DataDir: dataDir, LibDir: libDir, Lookup: lookup, Assistants: a, Voice: vh, Version: version, Log: log,
		Settings: func(ctx context.Context) (telegram.Settings, error) {
			d, err := telegramLoad(ctx, conn)
			return d.Telegram, err
		},
		Seal: func(b []byte) ([]byte, error) { return kr.Seal(secrets.PurposeTelegram, aad, b) },
		Open: func(b []byte) ([]byte, error) { return kr.Open(secrets.PurposeTelegram, aad, b) },
		Lib:  func(path string) (td.Lib, error) { return td.Load(path) },
	}
}

// noAssistants are for the terminal login, which answers no one.
type noAssistants struct{}

func (noAssistants) Configured() []persona.Operator { return nil }
func (noAssistants) Down(string) bool               { return false }
func (noAssistants) Ready() bool                    { return true }
func (noAssistants) Starting(string) bool           { return false }
func (noAssistants) FirstResume() <-chan struct{}   { return nil }
func (noAssistants) Missed(context.Context, int64) ([]int64, error) {
	return nil, nil
}
func (noAssistants) Message(context.Context, string, front.Msg) (front.Output, error) {
	return front.Output{}, errors.New("no assistants")
}
func (noAssistants) SetLive(context.Context, string, string, bool) (front.Output, error) {
	return front.Output{}, errors.New("no assistants")
}
func (noAssistants) Greeted(context.Context, string, string, string) error    { return nil }
func (noAssistants) Greetings(string) []string                                { return nil }
func (noAssistants) Emit(trace.Item)                                          {}
func (noAssistants) Waiting(context.Context, string) ([]front.Waiting, error) { return nil, nil }
func (noAssistants) SentNote(context.Context, string, int64, string) (string, error) {
	return "", nil
}

func (noAssistants) CallHome(context.Context, string, front.Delivery, string) error {
	return errors.New("no assistants")
}

// What serve uses that a test of the whole of it can't have: the models'
// processes and a Telegram account (variables for the tests).
var (
	startAssistant = assistant.Start
	// standIns take the places of serve's own gateways, by their channels.
	standIns []live.Gateway
)

// telegramLoad and the delays between the tries to start the gateway
// (variables for the tests).
var (
	telegramLoad       = setup.Load
	telegramRetryFirst = 3 * time.Second
	telegramRetryMax   = time.Minute
)

// telegramParts are what startTelegram needs.
type telegramParts struct {
	DB      *store.DB
	DataDir string
	LibDir  string
	// Lookup and SecretCheck are set by startTelegram (secretAccess).
	Lookup assistant.Lookup
	// SecretCheck goes to the assistants with Lookup.
	SecretCheck assistant.SecretCheck
	Keyring     *keyring.Keyring
	Voice       *voice.Holder
	Workers     brain.Workers
	Files       *attachment.Store
	Items       trace.Sink
	// Flush waits until what went to Items is written to DB.
	Flush func()
	// Unwritten says that some of it is still to be tried again (live.Config).
	Unwritten func() bool
	// ServiceTools returns the MCP servers' tool names (the brain's
	// advisor).
	ServiceTools func() map[string][]string
	Bus          *pubsub.Bus[changefeed.Change]
	Memory       *memory.Service
	// App is the iOS app's gateway.
	App *iosapp.Gateway
	// Chats are the web chat's and the API channel's gateways, by source.
	Chats map[string]*webchat.Gateway
	Log   *slog.Logger
}

// startTelegram starts the live assistants and the gateway when Telegram is
// enabled, and follows the setup: a telegram settings or secret change
// restarts the account; an operators' change rebuilds the assistants and
// finds the accounts again. stop ends them and waits. lm is the live
// assistants, for the console's brain page.
func startTelegram(ctx context.Context, access secretAccess, p telegramParts) (svc *telegram.Service, lm *live.Manager, stop func()) {
	p = access.telegram(p)
	conn, log, bus := p.DB, p.Log, p.Bus
	// An assistant that starts late has an operator whose account is still to
	// be found.
	late := make(chan struct{}, 1)
	lm = live.New(live.Config{DB: conn, Items: p.App.Items(p.Items), Flush: p.Flush, Unwritten: p.Unwritten, Lookup: p.Lookup, SecretCheck: p.SecretCheck, Workers: p.Workers, Attachments: p.Files, ServiceTools: p.ServiceTools, Memory: p.Memory, Homes: p.App, Log: log, Start: startAssistant,
		Started: func() {
			select {
			case late <- struct{}{}:
			default:
			}
		}})
	cfg := telegramConfig(conn, p.DataDir, p.LibDir, p.Lookup, p.Keyring, lm, p.Voice, log)
	cfg.Attachments, cfg.KeepVoice = p.Files, p.App.KeepVoice
	svc = telegram.NewService(cfg)
	// Every gateway is there before an assistant starts, so that nothing
	// finds its channel without one.
	for _, g := range p.Chats {
		lm.AddGateway(g)
	}
	var loaded atomic.Bool // the account has been started, or found off
	for _, g := range fallbacks(svc, &loaded, p.Chats[webchat.Source], lm.Emit) {
		lm.AddGateway(g)
	}
	lm.AddGateway(p.App)
	for _, g := range standIns {
		lm.AddGateway(g)
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	// What can take as long as an assistant takes to start, a pull of its
	// image included, runs beside the loop and the account's start.
	var beside sync.WaitGroup
	// A shutdown must not wait for an assistant that is starting.
	context.AfterFunc(ctx, lm.Interrupt)
	start := func() error {
		d, err := telegramLoad(ctx, conn)
		if err != nil {
			return fmt.Errorf("load the setup: %w", err)
		}
		if d.Telegram.Enabled {
			ensured := make(chan struct{})
			beside.Go(func() {
				defer close(ensured)
				if err := lm.Ensure(); err != nil {
					log.Warn("live: start", "err", err)
				}
				// Who is down is known now.
				select {
				case late <- struct{}{}:
				default:
				}
			})
			// The gateway needs the operators, not their assistants.
			select {
			case <-lm.SetupRead():
			case <-ensured:
			case <-ctx.Done():
			}
		}
		if err := svc.Reload(ctx); err != nil {
			return err
		}
		loaded.Store(true)
		st := svc.Status()
		log.Info("telegram", "state", st.State, "calls", st.Calls)
		return nil
	}
	// Every gateway is registered: what a restart cut in the app goes on.
	if err := p.App.Start(ctx, lm); err != nil {
		log.Warn("iosapp: start", "err", err)
	}
	go func() {
		defer close(done)
		sub := bus.Subscribe(64)
		defer sub.Close()
		var restart, changed <-chan time.Time
		// A start that fails is tried again after growing delays; a change
		// of the settings brings the next try forward.
		delay := telegramRetryFirst
		var warned time.Time
		attempt := func() {
			err := start()
			if ctx.Err() != nil {
				return
			}
			svc.SetStartError(err)
			if err == nil {
				delay, warned = telegramRetryFirst, time.Time{}
				return
			}
			if time.Since(warned) >= 10*time.Minute {
				warned = time.Now()
				log.Warn("telegram: start; trying again", "err", err)
			} else {
				log.Debug("telegram: start; trying again", "err", err)
			}
			restart = time.After(delay)
			delay = min(2*delay, telegramRetryMax)
		}
		attempt()
		for {
			select {
			case <-ctx.Done():
				lm.Drain() // while the gateway still delivers
				svc.Close()
				_ = lm.Close()
				beside.Wait()
				p.App.Close()
				return
			case c := <-sub.C():
				switch {
				case c.Type == "secret":
					// A secret may be the account's or one the assistants were
					// missing (an MCP server's, say): restart both.
					restart = time.After(time.Second)
					changed = time.After(2 * time.Second)
				case c.Type == setup.KindSettings && c.ID == setup.SettingsTelegram:
					restart = time.After(time.Second)
				case playground.Affects(c, setup.Kinds):
					changed = time.After(2 * time.Second)
				}
			case <-late:
				beside.Go(func() { svc.Changed(ctx) })
			case <-restart:
				restart = nil
				attempt()
			case <-changed:
				changed = nil
				beside.Go(func() {
					lm.Changed(ctx)
					svc.Changed(ctx)
				})
			}
		}
	}()
	return svc, lm, func() { cancel(); <-done }
}

// fallbacks are the gateways of the channels that may have nothing to carry a
// delivery: Telegram without its account, and the desktop, which has no
// gateway yet. What they can't carry goes to the web chat.
func fallbacks(svc *telegram.Service, loaded *atomic.Bool, web *webchat.Gateway, record func(trace.Item)) []*live.Fallback {
	return []*live.Fallback{
		{Of: "telegram", Web: web, Record: record, Calls: []string{telegram.SourceCall, telegram.SourceVideoCall},
			NotSent: telegram.NotSent,
			Account: func(operator string) (live.Gateway, bool) {
				g := svc.Gateway()
				if g == nil || svc.Status().State != telegram.StateReady || !g.Knows(operator) {
					return nil, false
				}
				return g, true
			},
			Pending: func() bool {
				if !loaded.Load() {
					return true
				}
				st := svc.Status()
				// Ready without operators: their accounts are being found.
				return st.State == "starting" || st.State == telegram.StateReady && st.Operators == nil
			}},
		{Of: "desktop", Web: web, Record: record},
	}
}

// telegramCheck is the gateway's health check.
func telegramCheck(svc *telegram.Service) health.Check {
	return health.Check{Name: "telegram", Func: func(context.Context) error {
		if err := svc.StartError(); err != nil {
			return health.Degrade("not_started", err)
		}
		if err := svc.Healthy(); err != nil {
			return health.Degrade(svc.Status().State, err)
		}
		return nil
	}}
}

// assistantsCheck is the live assistants' health check: degraded while an
// operator's assistant didn't start or its brain runs without an MCP server.
func assistantsCheck(lm *live.Manager) health.Check {
	return health.Check{Name: "assistants", Func: func(context.Context) error {
		all := lm.Problems()
		if len(all) == 0 {
			return nil
		}
		var lines []string
		failed, unreadable := false, false
		for _, id := range slices.Sorted(maps.Keys(all)) {
			for _, why := range all[id] {
				failed = failed || strings.HasPrefix(why, "the assistant didn't start") || strings.HasPrefix(why, live.BrainDown)
				unreadable = unreadable || strings.HasPrefix(why, live.SetupUnreadable)
				if id != "" { // "" is a start that didn't get to the operators
					why = "operator " + id + ": " + why
				}
				lines = append(lines, why)
			}
		}
		code := "mcp_missing"
		switch {
		case failed:
			code = "not_started"
		case unreadable:
			code = "setup_unreadable"
		}
		return health.Degrade(code, errors.New(strings.Join(lines, "; ")))
	}}
}
