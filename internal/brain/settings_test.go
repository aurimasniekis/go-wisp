package brain

import (
	"strings"
	"testing"
)

func TestWorkerSettings(t *testing.T) {
	good := Settings{Workers: WorkerSettings{Allow: []string{"Bash(go test:*)"}}}
	if err := good.Validate(); err != nil {
		t.Fatalf("good settings: %v", err)
	}
	bad := Settings{Workers: WorkerSettings{Allow: []string{" "}}}
	if err := bad.Validate(); err == nil || !strings.Contains(err.Error(), "empty rule") {
		t.Fatalf("bad settings: %v", err)
	}
}
