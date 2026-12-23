package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// fakeTD is TDLib's JSON interface with a scripted login.
type fakeTD struct {
	mu   sync.Mutex
	out  chan string
	sent []map[string]any
	n    int32
	// noMe is how many times getMe fails.
	noMe int
}

func newFakeTD() *fakeTD { return &fakeTD{out: make(chan string, 1024)} }

func (f *fakeTD) CreateClientID() int32 {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.n++
	f.auth(f.n, "authorizationStateWaitTdlibParameters", nil)
	return f.n
}

func (f *fakeTD) push(client int32, v map[string]any) {
	v["@client_id"] = client
	b, _ := json.Marshal(v)
	f.out <- string(b)
}

func (f *fakeTD) auth(client int32, state string, extra map[string]any) {
	st := map[string]any{"@type": state}
	for k, v := range extra {
		st[k] = v
	}
	f.push(client, map[string]any{"@type": "updateAuthorizationState", "authorization_state": st})
}

func (f *fakeTD) Send(client int32, request string) {
	var req map[string]any
	_ = json.Unmarshal([]byte(request), &req)
	f.mu.Lock()
	f.sent = append(f.sent, req)
	f.mu.Unlock()
	ok := map[string]any{"@type": "ok", "@extra": req["@extra"]}
	switch req["@type"] {
	case "getOption":
		f.push(client, map[string]any{"@type": "optionValueString", "value": "1.8.61", "@extra": req["@extra"]})
	case "setTdlibParameters":
		f.push(client, ok)
		f.auth(client, "authorizationStateWaitPhoneNumber", nil)
	case "setAuthenticationPhoneNumber":
		f.push(client, ok)
		f.auth(client, "authorizationStateWaitCode", nil)
	case "checkAuthenticationCode":
		if req["code"] != "12345" {
			f.push(client, map[string]any{"@type": "error", "code": 400, "message": "PHONE_CODE_INVALID", "@extra": req["@extra"]})
			return
		}
		f.push(client, ok)
		f.auth(client, "authorizationStateWaitPassword", map[string]any{"password_hint": "the usual"})
	case "checkAuthenticationPassword":
		f.push(client, ok)
		f.auth(client, "authorizationStateReady", nil)
	case "getMe":
		f.mu.Lock()
		fail := f.noMe > 0
		f.noMe--
		f.mu.Unlock()
		if fail {
			f.push(client, map[string]any{"@type": "error", "code": 500, "message": "later", "@extra": req["@extra"]})
			return
		}
		f.push(client, map[string]any{"@type": "user", "id": 42, "first_name": "Wisp", "last_name": "",
			"usernames": map[string]any{"active_usernames": []string{"wisp_bot_account"}}, "@extra": req["@extra"]})
	case "logOut":
		f.push(client, ok)
		f.auth(client, "authorizationStateLoggingOut", nil)
		f.auth(client, "authorizationStateClosed", nil)
	case "close":
		f.auth(client, "authorizationStateClosed", nil)
	}
}

func (f *fakeTD) Receive(timeout float64) string {
	select {
	case s := <-f.out:
		return s
	case <-time.After(time.Duration(timeout * float64(time.Second))):
		return ""
	}
}

func (f *fakeTD) Execute(string) string { return `{"@type":"error","code":400,"message":"no"}` }

func (f *fakeTD) params() map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, r := range f.sent {
		if r["@type"] == "setTdlibParameters" {
			return r
		}
	}
	return nil
}

func TestSessionLogin(t *testing.T) {
	lib := newFakeTD()
	ready := make(chan struct{}, 4)
	dir := t.TempDir()
	s, err := OpenSession(t.Context(), SessionConfig{Lib: lib, Dir: dir, Key: []byte("0123456789abcdef0123456789abcdef"),
		Settings: Settings{APIID: 99}, APIHash: "hash", Version: "test", OnReady: func(context.Context) { ready <- struct{}{} }})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(context.Background())
	wait := func(state string) {
		t.Helper()
		deadline := time.Now().Add(waitLimit)
		for s.Status().State != state {
			if time.Now().After(deadline) {
				t.Fatalf("state %q, want %q", s.Status().State, state)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	wait(StatePhone)
	if p := lib.params(); p == nil || p["api_id"] != float64(99) || p["api_hash"] != "hash" || p["database_directory"] != dir {
		t.Fatalf("parameters %v", p)
	}
	ctx := t.Context()
	if err := s.Code(ctx, "1"); !errors.Is(err, ErrLoginState) {
		t.Fatalf("code before phone: %v", err)
	}
	if err := s.Phone(ctx, "+37060000000"); err != nil {
		t.Fatal(err)
	}
	wait(StateCode)
	if err := s.Code(ctx, "999"); err == nil {
		t.Fatal("a wrong code: no error")
	}
	if err := s.Code(ctx, "12345"); err != nil {
		t.Fatal(err)
	}
	wait(StatePassword)
	if s.Status().Hint != "the usual" {
		t.Fatalf("hint %q", s.Status().Hint)
	}
	if err := s.Password(ctx, "secret"); err != nil {
		t.Fatal(err)
	}
	wait(StateReady)
	select {
	case <-ready:
	case <-time.After(waitLimit):
		t.Fatal("OnReady not called")
	}
	if me := s.Status().Me; me == nil || me.ID != 42 || me.Username != "wisp_bot_account" {
		t.Fatalf("me %+v", me)
	}
	// Logging out starts a new client, ready for the next login.
	if err := s.Logout(ctx); err != nil {
		t.Fatal(err)
	}
	wait(StatePhone)
}

func TestDatabaseKey(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "tg")
	seal := func(b []byte) ([]byte, error) { return append([]byte("sealed:"), b...), nil }
	open := func(b []byte) ([]byte, error) { return bytes.TrimPrefix(b, []byte("sealed:")), nil }
	k1, err := DatabaseKey(dir, seal, open)
	if err != nil || len(k1) != 32 {
		t.Fatalf("%x %v", k1, err)
	}
	k2, err := DatabaseKey(dir, seal, open)
	if err != nil || !bytes.Equal(k1, k2) {
		t.Fatalf("the key changed: %x %x %v", k1, k2, err)
	}
}
