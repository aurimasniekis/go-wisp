package assistant

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/aurimasniekis/go-wisp/internal/brain"
	brainclaude "github.com/aurimasniekis/go-wisp/internal/brain/claude"
	"github.com/aurimasniekis/go-wisp/internal/setup"
)

// scriptDocker puts a docker of the test's own first on PATH.
func scriptDocker(t *testing.T, script string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte("#!/bin/sh\n"+script), 0o700); err != nil { //nolint:gosec // a test's own program
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// TestStartContainerLogs: the brain's engine logs where wisp does.
func TestStartContainerLogs(t *testing.T) {
	scriptDocker(t, "echo 0123456789abcdef\n")
	log := slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))
	eng, stop, err := startContainer(t.Context(), setup.Data{Brain: brain.Settings{Image: "brain:test"}}, func(string) string { return "test" }, nil, "", log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stop() })
	inner, ok := eng.(*containerEngine).eng.(*brainclaude.Engine)
	if !ok {
		t.Fatalf("engine = %T", eng.(*containerEngine).eng)
	}
	// The logger is not exported: compare what the engine holds.
	if got := reflect.ValueOf(inner).Elem().FieldByName("cfg").FieldByName("Log").Pointer(); got != reflect.ValueOf(log).Pointer() {
		t.Error("the engine has another logger")
	}
}
