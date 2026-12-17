package assistant

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/hostexec"
)

// TestRemoveStaleContainers: a container labelled with this wisp's owner is
// removed at start; one of another owner is left alone. It needs Docker and
// the brain image (make brain-image).
func TestRemoveStaleContainers(t *testing.T) {
	const image = "wisp-brain:latest"
	if err := exec.Command("docker", "image", "inspect", image).Run(); err != nil {
		t.Skip("needs docker and " + image)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	start := func(who string) *hostexec.Host {
		h, err := hostexec.StartContainer(ctx, hostexec.EngineDocker, image, hostexec.WithRunArgs("--label", ContainerLabel+"="+who))
		if err != nil {
			var ee *hostexec.ExitError
			if errors.As(err, &ee) {
				t.Fatalf("%v: %s", err, ee.Stderr)
			}
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = h.Close() })
		return h
	}
	me := "test-" + time.Now().Format("150405.000000")
	start(me)
	start(me)
	other := start(me + "-other")
	SetContainerOwner(me)
	t.Cleanup(func() { SetContainerOwner("") })
	n, err := RemoveStaleContainers(ctx)
	if err != nil || n != 2 {
		t.Fatalf("removed %d, %v; want 2", n, err)
	}
	out, err := exec.CommandContext(ctx, "docker", "ps", "-q", "--filter", "label="+ContainerLabel+"="+me+"-other").Output()
	if err != nil || len(strings.Fields(string(out))) != 1 {
		t.Fatalf("another owner's container was touched: %q, %v (%s)", out, err, other)
	}
}
