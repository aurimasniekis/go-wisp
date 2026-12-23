package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/live"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/telegram"
	"github.com/aurimasniekis/go-wisp/internal/telegram/td"
	"github.com/aurimasniekis/go-wisp/internal/trace"
	"github.com/aurimasniekis/go-wisp/internal/webchat"
)

// accountTD is TDLib for an account that is logged in as soon as it has its
// parameters.
type accountTD struct {
	out  chan string
	mu   sync.Mutex
	sent int // messages taken
	// onSend, when set, is given a message instead of TDLib answering it.
	onSend func()
}

func (f *accountTD) push(v map[string]any) {
	v["@client_id"] = 1
	b, _ := json.Marshal(v)
	f.out <- string(b)
}

func (f *accountTD) auth(state string) {
	f.push(map[string]any{"@type": "updateAuthorizationState", "authorization_state": map[string]any{"@type": state}})
}

func (f *accountTD) CreateClientID() int32 {
	f.auth("authorizationStateWaitTdlibParameters")
	return 1
}

func (f *accountTD) Send(_ int32, request string) {
	var req map[string]any
	_ = json.Unmarshal([]byte(request), &req)
	answer := map[string]any{"@type": "ok", "@extra": req["@extra"]}
	switch req["@type"] {
	case "setTdlibParameters":
		f.push(answer)
		f.auth("authorizationStateReady")
		return
	case "close":
		f.auth("authorizationStateClosed")
		return
	case "getMe":
		answer = map[string]any{"@type": "user", "id": 42, "first_name": "Wisp", "@extra": req["@extra"]}
	case "sendMessage":
		f.mu.Lock()
		f.sent++
		onSend := f.onSend
		f.mu.Unlock()
		if onSend != nil {
			onSend()
			return
		}
		answer = map[string]any{"@type": "message", "id": 7, "@extra": req["@extra"]}
	}
	f.push(answer)
}

func (f *accountTD) Receive(timeout float64) string {
	select {
	case s := <-f.out:
		return s
	case <-time.After(time.Duration(timeout * float64(time.Second))):
		return ""
	}
}

func (f *accountTD) Execute(string) string { return `{"@type":"error","code":400,"message":"no"}` }

func (f *accountTD) taken() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sent
}

// twoOperators are one with a Telegram account and one without.
type twoOperators struct {
	noAssistants
	// resolved holds the end of finding the accounts until it is closed.
	resolved <-chan struct{}
}

// Problems is asked between the accounts being found and the service saying
// so.
func (o twoOperators) Problems() map[string][]string {
	<-o.resolved
	return nil
}

func (twoOperators) Configured() []persona.Operator {
	return []persona.Operator{{ID: "me", Telegram: "1001"}, {ID: "other"}}
}

func TestFallbacks(t *testing.T) {
	data := t.TempDir()
	ext := "so"
	if runtime.GOOS == "darwin" {
		ext = "dylib"
	}
	if err := os.MkdirAll(filepath.Join(data, "lib"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(data, "lib", "libtdjson."+ext), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var enabled atomic.Bool
	lib := &accountTD{out: make(chan string, 64)}
	resolved := make(chan struct{})
	finish := sync.OnceFunc(func() { close(resolved) })
	defer finish()
	svc := telegram.NewService(telegram.ServiceConfig{DataDir: data, LibDir: filepath.Join(data, "lib"),
		Settings: func(context.Context) (telegram.Settings, error) {
			return telegram.Settings{Enabled: enabled.Load(), APIID: 1, APIHash: "${TG_HASH}"}, nil
		},
		Lookup:     func(string) string { return "hash" },
		Seal:       func(b []byte) ([]byte, error) { return append([]byte(nil), b...), nil },
		Open:       func(b []byte) ([]byte, error) { return b, nil },
		Assistants: twoOperators{resolved: resolved},
		Lib:        func(string) (td.Lib, error) { return lib, nil },
	})
	defer svc.Close()

	var loaded atomic.Bool
	web := webchat.New("web")
	var records int
	gateways := map[string]*live.Fallback{}
	for _, g := range fallbacks(svc, &loaded, web, func(trace.Item) { records++ }) {
		gateways[g.Channel()] = g
	}
	tg, desktop := gateways["telegram"], gateways["desktop"]
	if tg == nil || desktop == nil {
		t.Fatalf("gateways %v", gateways)
	}
	// Without it every redirected send would say it may have arrived.
	if tg.NotSent == nil || !tg.NotSent(telegram.ErrNotResolved) {
		t.Error("the Telegram fallback doesn't know a send that sent nothing")
	}

	// deliver says what the web chat got of it.
	deliver := func(g *live.Fallback, operator, target string) []webchat.Message {
		t.Helper()
		before, _ := web.Messages(operator, 0)
		if err := g.Deliver(t.Context(), persona.Operator{ID: operator}, front.Delivery{Kind: front.KindSend, Target: target, Text: "Hello."}, "t1"); err != nil {
			t.Fatal(err)
		}
		after, _ := web.Messages(operator, 0)
		return after[len(before):]
	}
	inWeb := func(operator, text string) {
		t.Helper()
		got := deliver(tg, operator, telegram.SourceChat)
		if len(got) != 1 || got[0].Text != text || got[0].For != "telegram" {
			t.Fatalf("%s: web chat %+v", operator, got)
		}
	}

	if !tg.Connecting() {
		t.Error("not connecting before the account was started")
	}
	if err := svc.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	loaded.Store(true)
	if tg.Connecting() {
		t.Error("connecting with Telegram off")
	}
	inWeb("me", "Hello.")
	if _, ok := tg.Account("me"); ok {
		t.Error("an account with Telegram off")
	}

	enabled.Store(true)
	if err := svc.Reload(t.Context()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the operator's account", func() bool { _, ok := tg.Account("me"); return ok })
	// The account can be reached before the service has done finding them: a
	// restart's resume still waits, but a delivery goes to Telegram already.
	if !tg.Connecting() {
		t.Error("not connecting while the accounts are being found")
	}
	if got := deliver(tg, "me", telegram.SourceChat); len(got) != 0 || lib.taken() != 1 {
		t.Errorf("finding the accounts: web chat %+v, %d sent", got, lib.taken())
	}
	finish()
	waitFor(t, "the end of connecting", func() bool { return !tg.Connecting() })
	if got := deliver(tg, "me", telegram.SourceChat); len(got) != 0 || lib.taken() != 2 {
		t.Errorf("ready: web chat %+v, %d sent", got, lib.taken())
	}
	inWeb("other", "Hello.") // no Telegram account
	if got := deliver(desktop, "me", "desktop_text"); len(got) != 1 || got[0].For != "desktop" {
		t.Errorf("desktop: web chat %+v", got)
	}
	if err := tg.Deliver(t.Context(), persona.Operator{ID: "other"}, front.Delivery{Kind: front.KindCall, Target: telegram.SourceCall}, "t1"); err == nil {
		t.Error("a call without an account: no error")
	}

	// Telegram is turned off while a message is being sent.
	lib.mu.Lock()
	lib.onSend = func() {
		enabled.Store(false)
		if err := svc.Reload(context.Background()); err != nil {
			t.Error(err)
		}
	}
	lib.mu.Unlock()
	records = 0
	got := deliver(tg, "me", telegram.SourceChat)
	if len(got) != 1 || !strings.HasPrefix(got[0].Text, "Hello.\n\n(This may also have arrived") || records != 1 {
		t.Errorf("turned off while sending: web chat %+v, %d records", got, records)
	}
}
