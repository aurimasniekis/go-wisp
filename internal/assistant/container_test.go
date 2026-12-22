package assistant

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/claude/headless"
	"github.com/aurimasniekis/go-x/claude/settings"
	"github.com/aurimasniekis/go-x/hostexec"
	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aurimasniekis/go-wisp/internal/brain"
	brainclaude "github.com/aurimasniekis/go-wisp/internal/brain/claude"
	"github.com/aurimasniekis/go-wisp/internal/setup"
)

// TestReplacesRemovedContainer: after the brain's container is removed by
// hand, the next start runs in a new one, without a model call (no network).
// It needs Docker and the brain image (make brain-image).
func TestReplacesRemovedContainer(t *testing.T) {
	const image = "wisp-brain:latest"
	if err := exec.Command("docker", "image", "inspect", image).Run(); err != nil {
		t.Skip("needs docker and " + image)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	me := "test-replace-" + time.Now().Format("150405.000000")
	SetContainerOwner(me)
	t.Cleanup(func() { SetContainerOwner(""); _ = SetContainerLimits(ContainerLimits{}) })
	if err := SetContainerLimits(ContainerLimits{Network: "none"}); err != nil {
		t.Fatal(err)
	}
	mine := func() []string {
		out, err := exec.CommandContext(ctx, "docker", "ps", "-aq", "--filter", "label="+ContainerLabel+"="+me).Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.Fields(string(out))
	}
	d := setup.Data{Brain: brain.Settings{Image: image}}
	eng, stop, err := startContainer(ctx, d, func(string) string { return "not-a-real-key" }, nil, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stop() })
	// claude gets an API address inside the container where nothing answers,
	// so a start doesn't wait on the network it hasn't got.
	ce := eng.(*containerEngine)
	ce.engine = func(h *hostexec.Host) brain.Engine {
		return brainclaude.New(brainclaude.Config{Host: h, Auth: settings.Auth{APIKey: "not-a-real-key"}, Options: []headless.Option{
			headless.WithEnv("ANTHROPIC_BASE_URL", "http://127.0.0.1:9"),
			headless.WithEnv("CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC", "1")}})
	}
	ce.eng = ce.engine(ce.host)
	start := func(resume string) {
		t.Helper()
		conv, err := eng.Start(ctx, brain.StartSpec{Thread: "J1", Prompt: "p", Resume: resume,
			Servers: map[string]*mcp.Server{"brain": mcp.NewServer(&mcp.Implementation{Name: "brain", Version: "v0"}, nil)}})
		if err != nil {
			t.Fatal(err)
		}
		if afresh := conv.(brain.Afresher).Afresh(); afresh != (resume != "") {
			t.Fatalf("begun afresh: %v", afresh)
		}
		if err := conv.Close(); err != nil {
			t.Log("close:", err)
		}
	}
	start("")
	before := mine()
	if len(before) != 1 {
		t.Fatalf("containers: %v", before)
	}
	if err := exec.CommandContext(ctx, "docker", "rm", "-f", before[0]).Run(); err != nil {
		t.Fatal(err)
	}
	// The conversation it resumes went with the container.
	start(uuid.NewString())
	after := mine()
	if len(after) != 1 || after[0] == before[0] {
		t.Fatalf("containers: before %v, after %v", before, after)
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if left := mine(); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}

// TestContainerGone: a removed container is gone; a stopped one only when it
// stays stopped, so a restart doesn't replace it.
func TestContainerGone(t *testing.T) {
	wait := restartWait
	restartWait = time.Millisecond
	t.Cleanup(func() { restartWait = wait })
	for name, tt := range map[string]struct {
		// answers are inspect's, call by call: true, false or an error.
		answers []string
		want    bool
	}{
		"running":       {answers: []string{"true"}},
		"restarting":    {answers: []string{"false", "true"}},
		"stopped":       {answers: []string{"false", "false"}, want: true},
		"removed":       {answers: []string{"No such container: x"}, want: true},
		"removed later": {answers: []string{"false", "No such container: x"}, want: true},
		"daemon down":   {answers: []string{"Cannot connect to the Docker daemon"}},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			script := "#!/bin/sh\nif [ \"$1\" != container ]; then echo 0123456789abcdef; exit; fi\necho >>'" + dir + "/n'\ncase $(wc -l <'" + dir + "/n') in\n"
			for i, a := range tt.answers {
				out := "echo " + a
				if a != "true" && a != "false" {
					out = "echo '" + a + "' >&2; exit 1"
				}
				script += fmt.Sprintf("*%d) %s ;;\n", i+1, out)
			}
			if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script+"esac\n"), 0o700); err != nil { //nolint:gosec // a test's own program
				t.Fatal(err)
			}
			t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			h, err := hostexec.StartContainer(t.Context(), hostexec.EngineDocker, "brain:test")
			if err != nil {
				t.Fatal(err)
			}
			if got := containerGone(t.Context(), h); got != tt.want {
				t.Errorf("gone = %v, want %v", got, tt.want)
			}
		})
	}
}
