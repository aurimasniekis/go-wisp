package assistant

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/aurimasniekis/go-x/hostexec"

	"github.com/aurimasniekis/go-wisp/internal/brain"
)

// containerEngine runs the brain's sessions in one container, and starts
// another when that one is gone. It implements brain.Engine.
type containerEngine struct {
	run    func(ctx context.Context) (*hostexec.Host, error)
	engine func(*hostexec.Host) brain.Engine
	log    *slog.Logger

	// mu is held while a container is replaced, so there is only ever one.
	mu     sync.Mutex
	host   *hostexec.Host
	eng    brain.Engine
	closed bool
}

// replaceTimeout bounds starting a container that replaces a lost one.
const replaceTimeout = time.Minute

func newContainerEngine(ctx context.Context, log *slog.Logger, run func(context.Context) (*hostexec.Host, error), engine func(*hostexec.Host) brain.Engine) (*containerEngine, error) {
	host, err := run(ctx)
	if err != nil {
		return nil, err
	}
	return &containerEngine{run: run, engine: engine, log: log, host: host, eng: engine(host)}, nil
}

// Start starts a session in the container. When that fails because the
// container is gone, it starts a new one and tries there, once.
func (e *containerEngine) Start(ctx context.Context, spec brain.StartSpec) (brain.Conversation, error) {
	e.mu.Lock()
	host, eng := e.host, e.eng
	e.mu.Unlock()
	conv, err := eng.Start(ctx, spec)
	if err == nil || ctx.Err() != nil {
		return conv, err
	}
	next, replaceErr := e.replace(ctx, host)
	if replaceErr != nil {
		return nil, errors.Join(err, replaceErr)
	}
	if next == nil {
		return nil, err
	}
	return next.Start(ctx, spec)
}

// replace returns the engine of the container that takes old's place,
// starting it unless another session already did; nil when old is still
// there.
func (e *containerEngine) replace(ctx context.Context, old *hostexec.Host) (brain.Engine, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	switch {
	case e.closed:
		return nil, nil
	case e.host != old:
		return e.eng, nil
	case !containerGone(ctx, old):
		return nil, nil
	}
	// A turn that ends now must not cut docker run half way: that would
	// leave a container nothing removes.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), replaceTimeout)
	defer cancel()
	host, err := e.run(ctx)
	if err != nil {
		return nil, fmt.Errorf("replace the brain container: %w", err)
	}
	e.log.Warn("brain: the container was gone, started a new one", "old", old.String(), "new", host.String())
	_ = old.Close() // removes a stopped one; a removed one is no error worth telling
	e.host, e.eng = host, e.engine(host)
	return e.eng, nil
}

// Close removes the container.
func (e *containerEngine) Close() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.closed = true
	return e.host.Close()
}

// restartWait is how long a stopped container has to run again, as one that
// is being restarted does, before it counts as gone.
var restartWait = 2 * time.Second // a variable for the tests

// containerGone reports whether h's container no longer exists or has
// stopped and stays stopped. When Docker can't say, it is not gone.
func containerGone(ctx context.Context, h *hostexec.Host) bool {
	id := strings.TrimPrefix(h.String(), "docker:")
	removed, stopped := inspectContainer(ctx, id)
	if !stopped {
		return removed
	}
	select {
	case <-ctx.Done():
		return false
	case <-time.After(restartWait):
	}
	removed, stopped = inspectContainer(ctx, id)
	return removed || stopped
}

// inspectContainer reports whether Docker says the container id does not
// exist, or is not running.
func inspectContainer(ctx context.Context, id string) (removed, stopped bool) {
	out, err := exec.CommandContext(ctx, "docker", "container", "inspect", "--format", "{{.State.Running}}", id).Output() //nolint:gosec // fixed program; the id docker gave, no shell
	if ee, ok := errors.AsType[*exec.ExitError](err); ok {
		return strings.Contains(strings.ToLower(string(ee.Stderr)), "no such container"), false
	}
	return false, err == nil && strings.TrimSpace(string(out)) == "false"
}
