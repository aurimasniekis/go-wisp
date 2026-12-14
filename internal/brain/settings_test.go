package brain

import (
	"strings"
	"testing"
)

func TestWorkerSettings(t *testing.T) {
	good := Settings{Workers: WorkerSettings{Repos: map[string]string{"app": "/srv/app"}, Allow: []string{"Bash(go test:*)"}}}
	if err := good.Validate(); err != nil {
		t.Fatalf("good settings: %v", err)
	}
	bad := Settings{Workers: WorkerSettings{Repos: map[string]string{"my app": "/srv/app", "rel": "srv/app"}, Allow: []string{" "}}}
	err := bad.Validate()
	if err == nil {
		t.Fatal("bad settings pass")
	}
	for _, want := range []string{`"my app" is not a name`, `workers.repos.rel: "srv/app" is not an absolute path`, "empty rule"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%v lacks %q", err, want)
		}
	}
}
