package assistant

import (
	"context"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aurimasniekis/go-wisp/internal/brain"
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
	eng, stop, err := startContainer(ctx, d, func(string) string { return "not-a-real-key" }, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stop() })
	start := func(resume string) {
		t.Helper()
		conv, err := eng.Start(ctx, brain.StartSpec{Thread: "J1", Prompt: "p", Resume: resume,
			Servers: map[string]*mcp.Server{"brain": mcp.NewServer(&mcp.Implementation{Name: "brain", Version: "v0"}, nil)}})
		if err != nil {
			t.Fatal(err)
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
