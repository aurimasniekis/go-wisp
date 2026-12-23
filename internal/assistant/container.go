package assistant

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"slices"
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

// The bounds of the docker commands, so that a Docker that hangs holds up
// neither the assistant's start nor wisp's shutdown (variables for the
// tests).
var (
	// probeTimeout is how long the daemon has to answer.
	probeTimeout = 30 * time.Second
	// runTimeout is how long docker run has, a first pull of the image
	// included.
	runTimeout = 10 * time.Minute
	// removeTimeout is how long removing a container has.
	removeTimeout = 30 * time.Second
	// createWait is how long after a cut docker run its container is
	// looked for again.
	createWait = 2 * time.Second
)

// startLabel marks the container of one docker run, to find it when the run
// is cut off. Its value begins with processID, which tells this process's
// containers from those an earlier run left.
const startLabel = "wisp.brain.start"

var processID = rand.Text()

// swept is how far the removal of what an earlier run left has got.
var swept struct {
	sync.Mutex
	done, running bool
	failed        time.Time // when the last try did; zero before one has
}

// sweepEvery is the least time between two tries after a failed one (a
// variable for the tests).
var sweepEvery = 10 * time.Minute

// sweepStale removes what an earlier run of this wisp left, before the first
// container this one starts: a wisp that came up while Docker was down
// couldn't at its own start. Starts at the same time don't wait for it. One
// that fails is repeated by a later start, beside it, once in sweepEvery.
func sweepStale(ctx context.Context, log *slog.Logger) {
	if containerOwner() == unknownOwner {
		return // nobody's: another process's may be running
	}
	swept.Lock()
	again := !swept.failed.IsZero()
	if swept.done || swept.running || again && time.Since(swept.failed) < sweepEvery {
		swept.Unlock()
		return
	}
	swept.running = true
	swept.Unlock()
	if again {
		go sweep(context.WithoutCancel(ctx), log)
		return
	}
	sweep(ctx, log)
}

// sweep is one try; the caller has set swept.running.
func sweep(ctx context.Context, log *slog.Logger) {
	n, err := RemoveStaleContainers(ctx)
	swept.Lock()
	defer swept.Unlock()
	swept.running = false
	switch {
	case ctx.Err() != nil:
		return // cut off: the next start does it
	case err != nil:
		swept.failed = time.Now()
		log.Warn("brain: containers an earlier run left may remain", "err", err)
		return
	case n > 0:
		log.Info("brain: removed containers an earlier run left", "count", n)
	}
	swept.done = true
}

// ErrDockerUnavailable means that there is no Docker daemon wisp can use: none
// answers, or it refuses access.
var ErrDockerUnavailable = errors.New("docker is unavailable")

// ErrBrainContainer means that the brain's container didn't start.
var ErrBrainContainer = errors.New("brain container")

// DockerAvailable asks the daemon for its version. The error carries Docker's
// own message, and is ErrDockerUnavailable unless ctx ended.
func DockerAvailable(ctx context.Context) error {
	pctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	probe := exec.CommandContext(pctx, "docker", "version", "--format", "{{.Server.Version}}")
	probe.WaitDelay = time.Second
	_, err := probe.Output()
	if err == nil {
		return nil
	}
	if errors.Is(pctx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
		return fmt.Errorf("%w: docker didn't answer within %s", ErrDockerUnavailable, probeTimeout)
	}
	if ee, ok := errors.AsType[*exec.ExitError](err); ok {
		err = withMessage(fmt.Errorf("docker version: %w", err), ee.Stderr)
	} else {
		err = fmt.Errorf("docker version: %w", err)
	}
	if ctx.Err() != nil {
		return err
	}
	return fmt.Errorf("%w: %w", ErrDockerUnavailable, err)
}

// runContainer starts a brain container, once the daemon answers. The error
// carries Docker's own message.
func runContainer(ctx context.Context, image string, opts []hostexec.StartOption, log *slog.Logger) (*hostexec.Host, error) {
	if err := DockerAvailable(ctx); err != nil {
		return nil, err
	}
	sweepStale(ctx, log)
	rctx, cancel := context.WithTimeout(ctx, runTimeout)
	defer cancel()
	id := processID + "." + rand.Text()
	host, err := hostexec.StartContainer(rctx, hostexec.EngineDocker, image,
		append(slices.Clip(opts), hostexec.WithRunArgs("--label", startLabel+"="+id))...)
	if err == nil {
		return host, nil
	}
	if rctx.Err() != nil {
		removeCut(context.WithoutCancel(ctx), startLabel+"="+id)
		if errors.Is(rctx.Err(), context.DeadlineExceeded) {
			return nil, fmt.Errorf("docker run didn't finish in time: %w", err)
		}
		return nil, err
	}
	if ee, ok := errors.AsType[*hostexec.ExitError](err); ok {
		return nil, withMessage(err, ee.Stderr)
	}
	return nil, err
}

// removeCut removes the container of a docker run that was cut off. The
// daemon may make it all the same, a moment later (it stays "created"), so
// when there is none yet it looks once more.
func removeCut(ctx context.Context, label string) {
	ctx, cancel := context.WithTimeout(ctx, removeTimeout/3)
	defer cancel()
	if n, err := removeContainers(ctx, label); err != nil || n > 0 {
		return
	}
	select {
	case <-ctx.Done():
	case <-time.After(createWait):
		_, _ = removeContainers(ctx, label)
	}
}

// maxMessage bounds how much of Docker's message an error carries.
const maxMessage = 500

// withMessage adds what docker wrote on stderr to err, on one line and
// without its pointers to --help.
func withMessage(err error, stderr []byte) error {
	var lines []string
	for line := range strings.Lines(string(stderr)) {
		line = strings.TrimSpace(line)
		if line != "" && !strings.Contains(line, "--help'") {
			lines = append(lines, line)
		}
	}
	msg := strings.Join(lines, " ")
	if msg == "" {
		return err
	}
	if len(msg) > maxMessage {
		msg = "…" + strings.ToValidUTF8(msg[len(msg)-maxMessage:], "")
	}
	return fmt.Errorf("%w: %s", err, msg)
}

// removeContainers removes the containers with label, and returns how many.
func removeContainers(ctx context.Context, label string) (int, error) {
	ps := exec.CommandContext(ctx, "docker", "ps", "-aq", "--filter", "label="+label) //nolint:gosec // fixed program; the label is one argument, no shell
	ps.WaitDelay = time.Second
	out, err := ps.Output()
	if err != nil {
		return 0, fmt.Errorf("list brain containers: %w", err)
	}
	ids := strings.Fields(string(out))
	if len(ids) == 0 {
		return 0, nil
	}
	rm := exec.CommandContext(ctx, "docker", append([]string{"rm", "-f"}, ids...)...) //nolint:gosec // ids from docker ps
	rm.WaitDelay = time.Second
	if err := rm.Run(); err != nil {
		return 0, fmt.Errorf("remove brain containers: %w", err)
	}
	return len(ids), nil
}

// closeHost removes h's container, waiting removeTimeout at most: what is
// left then is removed when wisp starts again.
func closeHost(h *hostexec.Host) error {
	done := make(chan error, 1)
	go func() { done <- h.Close() }()
	select {
	case err := <-done:
		return err
	case <-time.After(removeTimeout):
		return fmt.Errorf("docker didn't remove the brain container within %s", removeTimeout)
	}
}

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
	_ = closeHost(old) // removes a stopped one; a removed one is no error worth telling
	e.host, e.eng = host, e.engine(host)
	return e.eng, nil
}

// Close removes the container.
func (e *containerEngine) Close() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.closed = true
	return closeHost(e.host)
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
