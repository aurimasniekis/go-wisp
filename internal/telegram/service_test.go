package telegram

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/telegram/td"
)

// A start that failed is not "off", nor what the last one that worked found;
// the hint says nothing of the setup.
func TestStatusNotStarted(t *testing.T) {
	s := NewService(ServiceConfig{Settings: func(context.Context) (Settings, error) { return Settings{}, nil }})
	defer s.Close()
	if err := s.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	s.SetStartError(errors.New("load the setup: secret-looking-value"))
	if st := s.Status(); st.State != StateNotStarted || st.Hint == "" || strings.Contains(st.Hint, "secret-looking-value") {
		t.Errorf("status %+v", st)
	}
	s.SetStartError(nil)
	if st := s.Status(); st.State != StateOff || st.Hint != "" {
		t.Errorf("status %+v", st)
	}
}

func TestService(t *testing.T) {
	data := t.TempDir()
	libDir := filepath.Join(data, "lib")
	settings := Settings{}
	lookup := map[string]string{}
	lib := newFakeTD()
	s := NewService(ServiceConfig{DataDir: data,
		Settings:   func(context.Context) (Settings, error) { return settings, nil },
		Lookup:     func(n string) string { return lookup[n] },
		Seal:       func(b []byte) ([]byte, error) { return append([]byte(nil), b...), nil },
		Open:       func(b []byte) ([]byte, error) { return b, nil },
		Assistants: &assistants{},
		Lib:        func(string) (td.Lib, error) { return lib, nil },
	})
	defer s.Close()
	ctx := t.Context()
	state := func() string { return s.Status().State }

	if err := s.Start(ctx); err != nil || state() != StateOff || s.Healthy() != nil {
		t.Fatalf("off: %v %s", err, state())
	}
	settings = Settings{Enabled: true, APIID: 1, APIHash: "${TG_HASH}"}
	if err := s.Reload(ctx); err != nil || state() != StateNotConfigured || s.Healthy() == nil {
		t.Fatalf("not configured: %v %s", err, state())
	}
	if err := s.Phone(ctx, "+37060000000"); err == nil {
		t.Fatal("a login step with no account: no error")
	}
	lookup["TG_HASH"] = "hash"
	if err := s.Reload(ctx); err != nil || state() != StateNoLibraries {
		t.Fatalf("no libraries: %v %s", err, state())
	}
	ext := "so"
	if runtime.GOOS == "darwin" {
		ext = "dylib"
	}
	if err := os.MkdirAll(libDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(libDir, "libtdjson."+ext), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(waitLimit)
	for state() != StatePhone {
		if time.Now().After(deadline) {
			t.Fatalf("state %s", state())
		}
		time.Sleep(5 * time.Millisecond)
	}
	if st := s.Status(); st.Calls || st.TDLib == "" {
		t.Fatalf("status %+v", st)
	}
	if err := s.Phone(ctx, "+37060000000"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(data, "telegram", "key.sealed")); err != nil {
		t.Fatalf("the database key was not kept: %v", err)
	}
}
