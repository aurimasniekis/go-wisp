package telegram

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/telegram/td"
)

// What waits for TDLib's verdict is forgotten when a new login is ready, not
// at the log-out, and a ready the same login says again changes nothing.
func TestNewLoginForgetsWhatWaits(t *testing.T) {
	data := t.TempDir()
	libDir := filepath.Join(data, "lib")
	if err := os.MkdirAll(libDir, 0o700); err != nil {
		t.Fatal(err)
	}
	ext := "so"
	if runtime.GOOS == "darwin" {
		ext = "dylib"
	}
	if err := os.WriteFile(filepath.Join(libDir, "libtdjson."+ext), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	lib := newFakeTD()
	s := NewService(ServiceConfig{DataDir: data,
		Settings: func(context.Context) (Settings, error) {
			return Settings{Enabled: true, APIID: 1, APIHash: "${TG_HASH}"}, nil
		},
		Lookup:     func(string) string { return "hash" },
		Seal:       func(b []byte) ([]byte, error) { return append([]byte(nil), b...), nil },
		Open:       func(b []byte) ([]byte, error) { return b, nil },
		Assistants: &assistants{},
		Lib:        func(string) (td.Lib, error) { return lib, nil },
	})
	defer s.Close()
	ctx := t.Context()
	if err := s.Start(ctx); err != nil {
		t.Fatal(err)
	}
	g := s.Gateway()
	until := func(what string, ok func() bool) {
		t.Helper()
		deadline := time.Now().Add(waitLimit)
		for !ok() {
			if time.Now().After(deadline) {
				t.Fatalf("no %s; state %s", what, s.Status().State)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	state := func(want string) {
		t.Helper()
		until("state "+want, func() bool { return s.Status().State == want })
	}
	login := func() {
		t.Helper()
		state(StatePhone)
		if err := s.Phone(ctx, "+37060000000"); err != nil {
			t.Fatal(err)
		}
		state(StateCode)
		if err := s.Code(ctx, "12345"); err != nil {
			t.Fatal(err)
		}
		state(StatePassword)
		if err := s.Password(ctx, "secret"); err != nil {
			t.Fatal(err)
		}
		state(StateReady)
	}
	waiting := func() (sending, early int) {
		g.mu.Lock()
		defer g.mu.Unlock()
		return len(g.sending), len(g.early)
	}
	kept := func(when string) {
		t.Helper()
		if sending, early := waiting(); sending != 1 || early != 1 {
			t.Fatalf("%s: %d sending and %d early, want 1 and 1", when, sending, early)
		}
	}

	login()
	g.queued(1, 100, queued{op: "sam", kind: "text"})
	g.Handle(ctx, confirm(2, 501))
	kept("logged in")

	// The same login says it is ready again. The verdict after it shows it has
	// been read.
	lib.auth(1, "authorizationStateReady", nil)
	lib.push(1, map[string]any{"@type": "updateMessageSendSucceeded", "old_message_id": 3,
		"message": map[string]any{"id": 502, "chat_id": samUser}})
	until("verdict", func() bool { _, early := waiting(); return early == 2 })
	if sending, _ := waiting(); sending != 1 {
		t.Fatalf("ready again: %d sending, want 1", sending)
	}
	g.mu.Lock()
	delete(g.early, sentID{samUser, 3})
	g.mu.Unlock()

	if err := s.Logout(ctx); err != nil {
		t.Fatal(err)
	}
	state(StatePhone)
	kept("logged out")

	login()
	if sending, early := waiting(); sending != 0 || early != 0 {
		t.Errorf("a new login: %d sending and %d early, want none", sending, early)
	}
}
