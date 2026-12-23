// Package assistant runs one operator's assistant from the stored setup:
// the Front, and the brain behind it through the hub when the setup names a
// brain image. `wisp chat` and the console's playground both run it.
package assistant

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/aurimasniekis/go-x/apperr"

	"github.com/aurimasniekis/go-x/claude/settings"
	"github.com/aurimasniekis/go-x/hostexec"

	"github.com/aurimasniekis/go-wisp/internal/brain"
	brainclaude "github.com/aurimasniekis/go-wisp/internal/brain/claude"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/front/claude"
	"github.com/aurimasniekis/go-wisp/internal/hub"
	"github.com/aurimasniekis/go-wisp/internal/memory"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/prompts"
	"github.com/aurimasniekis/go-wisp/internal/secrets"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/status"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

// Lookup returns a secret's value by name: from the secrets store, else
// from the environment. Values are never printed or logged.
type Lookup func(name string) string

// SecretCheck reports why the stored secret name does not open; nil when it
// opens or none is stored under that name.
type SecretCheck func(name string) error

// Options configure Start.
type Options struct {
	// Operator is the operator's id; empty means the first.
	Operator string
	// Sink receives the items (a conversation tracker in front of the
	// database).
	Sink trace.Sink
	// Brain runs the brain when the setup names its image.
	Brain bool
	// FrontAlone starts the Front without its brain when Docker is unavailable
	// or the brain's container doesn't start (Assistant.BrainDown), rather than
	// fail.
	FrontAlone bool
	// Deliver receives the output of the turns the brain's notes cause.
	Deliver func(front.Output)
	// NoteTurn begins each of those turns (hub.Config.NoteTurn).
	NoteTurn func(context.Context) (context.Context, func())
	// Lookup resolves the brain's credential and the MCP servers' secrets.
	Lookup Lookup
	// SecretCheck keeps a stored credential that does not open from being
	// replaced by another; nil without a secrets store.
	SecretCheck SecretCheck
	// StartBrain starts the brain's engine; StartContainer when nil.
	StartBrain func(ctx context.Context, d setup.Data, lookup Lookup) (brain.Engine, func() error, error)
	// FrontStart starts the Front's sessions; Claude Code when nil.
	FrontStart front.StartFunc
	// FindNote is front.Config.FindNote.
	FindNote func(ctx context.Context, id string) (front.Note, error)
	// Home is front.Config.Home, and Assign hub.Config.Assign.
	Home   func(ctx context.Context, job string) (string, error)
	Assign func(ctx context.Context, tasks ...front.Task) error
	// UsesApp is brain.Config.ByPlace.
	UsesApp func(ctx context.Context) (bool, error)
	// KeepSession keeps the Front's session however long it is idle (the
	// playground's lasts until it is cleared).
	KeepSession bool
	// Workers gives the brain's sessions workers; nil gives them none.
	Workers brain.Workers
	// Attachments are the files operators sent, for the brain's attachment
	// tool; nil leaves it out.
	Attachments brain.Attachments
	// State keeps the brain's sessions across restarts; nil keeps them in
	// memory.
	State brain.Store
	// Volume names a Docker volume for the brain container's /work (the
	// sessions' directories and Claude Code's transcripts), so a restarted
	// brain can resume its conversations; empty gives each start a fresh
	// /work. Used only when StartBrain is nil.
	Volume string
	// ServiceTools returns the MCP servers' tool names, for the brain's
	// advisor (brain.Config).
	ServiceTools func() map[string][]string
	// Memory keeps the operators' memory; the Front and the brain read the
	// operator's when the memory settings turn it on.
	Memory *memory.Service
	Log    *slog.Logger
}

// Assistant is one operator's running assistant.
type Assistant struct {
	Data     setup.Data
	Catalog  front.Catalog
	Persona  persona.Persona
	Operator persona.Operator
	Location *time.Location
	// Skipped are the brain's MCP servers left out at the start, each with
	// why (a secret not set, say).
	Skipped []string
	// BrainDown is why the brain isn't there, when the Front runs without it
	// (Options.FrontAlone); nil otherwise.
	BrainDown error

	handler interface {
		Handle(ctx context.Context, in front.Input) (front.Output, error)
	}
	hub     *hub.Hub
	front   *front.Front
	keep    bool // KeepSession
	cancel  context.CancelFunc
	done    chan struct{}
	stopEng func() error

	// The status: the fields set directly, and those computed from states
	// and events (docs/front.md, "Status from states and events").
	sink   trace.Sink
	logger *slog.Logger
	mapper *status.Mapper
	// rmu serializes refreshes: each computes and applies the status in turn,
	// so an older computation never replaces a newer one.
	rmu      sync.Mutex
	smu      sync.Mutex
	direct   front.Status
	computed front.Status
	problems map[string]string
	stopTick context.CancelFunc
	ticked   chan struct{}
}

// Start builds the assistant. With the brain, its hub runs until Close.
func Start(ctx context.Context, d setup.Data, o Options) (*Assistant, error) {
	c, p, op, err := d.For(o.Operator)
	if err != nil {
		return nil, err
	}
	loc, err := op.Location()
	if err != nil {
		return nil, err
	}
	if o.Sink == nil {
		o.Sink = trace.Discard
	}
	if o.FrontStart == nil {
		o.FrontStart = claude.Starter(claude.Config{Bare: c.Settings.Bare, MaxBudgetUSD: c.Settings.MaxBudgetUSD,
			Auth: HostAuth(o.Lookup, o.SecretCheck, c.Settings.Bare)})
	}
	m, err := status.New(c.Status, loc, nil)
	if err != nil {
		return nil, err
	}
	a := &Assistant{keep: o.KeepSession, Data: d, Catalog: c, Persona: p, Operator: op, Location: loc, sink: o.Sink, logger: o.Log, mapper: m,
		direct: front.Status{}, computed: front.Status{}, problems: map[string]string{}}
	fcfg := front.Config{Catalog: c, Persona: p, Operator: op, Sink: o.Sink, Start: o.FrontStart, FindNote: o.FindNote, Home: o.Home}
	var mem brain.Memory
	if o.Memory != nil && d.Memory.Enabled {
		r := o.Memory.For(op.ID)
		fcfg.Memory, mem = r, r
	}
	if !o.Brain || d.Brain.Image == "" {
		f, err := front.New(fcfg)
		if err != nil {
			return nil, err
		}
		a.handler, a.front = f, f
		a.startStatus(ctx)
		return a, nil
	}
	if o.Deliver == nil {
		return nil, errors.New("assistant: the brain needs Deliver")
	}
	// An MCP server the brain can't be given (a secret not set, say) costs only its own tools: the brain starts
	// with the rest, and the problem is recorded.
	var skipped []string
	d.Brain.MCP, skipped = usableMCP(d, d.Brain.MCP, o.Lookup)
	a.Skipped = skipped
	// The Front hears of the brain's services, so it knows a request about one is the brain's.
	c.Services = nil
	for _, name := range d.Brain.MCP {
		c.Services = append(c.Services, front.Service{Name: name, Summary: d.MCP[name].Summary})
	}
	a.Catalog = c
	fcfg.Catalog = a.Catalog
	start := o.StartBrain
	if start == nil {
		start = func(ctx context.Context, d setup.Data, lookup Lookup) (brain.Engine, func() error, error) {
			return startContainer(ctx, d, lookup, o.SecretCheck, o.Volume, o.Log)
		}
	}
	eng, stop, err := start(ctx, d, o.Lookup)
	if err != nil {
		err = fmt.Errorf("brain: %w", err)
		// Only for Docker's sake: a setup the brain can't start with fails.
		docker := errors.Is(err, ErrDockerUnavailable) || errors.Is(err, ErrBrainContainer)
		if !o.FrontAlone || !docker || ctx.Err() != nil {
			return nil, err
		}
		// The operator is still answered, and told that no work can be done.
		fcfg.NoWork = true
		f, ferr := front.New(fcfg)
		if ferr != nil {
			return nil, ferr
		}
		a.handler, a.front, a.BrainDown = f, f, err
		a.startStatus(ctx)
		return a, nil
	}
	// Recorded only for a brain that started: a failed start is tried again
	// and again.
	for _, p := range skipped {
		if o.Log != nil {
			o.Log.Warn("brain: MCP server left out", "operator", op.ID, "problem", p)
		}
		o.Sink.Emit(trace.Item{ID: trace.NewID(time.Now()), TS: time.Now(), Trace: op.ID, Type: "brain.problem",
			Actor: trace.Actor{Kind: trace.ActorBrain}, Data: map[string]any{"error": p, "what": "MCP server left out"}})
	}
	h, err := hub.New(hub.Config{Front: fcfg, Deliver: o.Deliver, NoteTurn: o.NoteTurn, Assign: o.Assign, Log: o.Log,
		Brain: brain.Config{Engine: eng, Model: d.Brain.Model, Location: loc, TurnTimeout: d.Brain.TurnTimeout,
			ParallelTurns: containerLimits().turns(),
			AskWait:       d.Brain.AskWait, Routines: d.Brain.Routines, Prompt: d.BrainPrompt, PromptRef: d.Prompts[prompts.Brain],
			Workers: o.Workers, Attachments: o.Attachments, Store: o.State, ByPlace: o.UsesApp, MCP: d.Brain.MCP, ServiceTools: o.ServiceTools, Memory: mem}})
	if err != nil {
		_ = stop()
		return nil, err
	}
	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	a.handler, a.hub, a.front, a.cancel, a.done, a.stopEng = h, h, h.Front(), cancel, make(chan struct{}), stop
	go func() { defer close(a.done); h.Run(runCtx) }()
	a.startStatus(ctx)
	return a, nil
}

// Handle runs a turn. A status in the input holds the fields set directly;
// the computed fields are merged in, and setting one of them is refused.
func (a *Assistant) Handle(ctx context.Context, in front.Input) (front.Output, error) {
	if in.Status != nil {
		for k := range in.Status {
			if a.mapper.Has(k) {
				return front.Output{}, apperr.New(apperr.CodeInvalid, "status field %q is computed from states and events; it cannot be set directly", k)
			}
		}
		a.smu.Lock()
		a.direct = maps.Clone(in.Status)
		in.Status = a.merged()
		a.smu.Unlock()
	}
	return a.handler.Handle(ctx, in)
}

// merged is the whole status; the caller holds smu.
func (a *Assistant) merged() front.Status {
	st := maps.Clone(a.direct)
	maps.Copy(st, a.computed)
	return st
}

// Status returns the fields set directly, and those computed.
func (a *Assistant) Status() (direct, computed front.Status) {
	a.smu.Lock()
	defer a.smu.Unlock()
	return maps.Clone(a.direct), maps.Clone(a.computed)
}

// World is what the assistant knows of the operator's world: the Pulse
// states and the latest event of each subject, and the status they give.
type World struct {
	States []WorldState `json:"states"`
	// Events are the latest event of each subject, newest first, at most
	// MaxWorldEvents.
	Events []WorldEvent `json:"events"`
	// Direct are the status fields set directly; Computed the ones the
	// status rules gave; Problems why a rule gave nothing, by field.
	Direct   front.Status      `json:"direct"`
	Computed front.Status      `json:"computed"`
	Fields   []string          `json:"fields"`
	Problems map[string]string `json:"problems,omitempty"`
}

// WorldState is one Pulse state.
type WorldState struct {
	Name   string    `json:"name"`
	Value  any       `json:"value"`
	Active bool      `json:"active"`
	Since  time.Time `json:"since,omitzero"`
}

// WorldEvent is the latest event on a subject.
type WorldEvent struct {
	Subject string         `json:"subject"`
	At      time.Time      `json:"at"`
	Data    map[string]any `json:"data,omitempty"`
}

// MaxWorldEvents bounds the events World returns.
const MaxWorldEvents = 100

// World returns what the assistant knows of the operator's world now.
func (a *Assistant) World() World {
	w := World{States: []WorldState{}, Events: []WorldEvent{}, Fields: a.mapper.Fields()}
	for name, s := range a.mapper.States() {
		w.States = append(w.States, WorldState{Name: name, Value: s.Value, Active: s.Active, Since: s.Since})
	}
	slices.SortFunc(w.States, func(x, y WorldState) int { return strings.Compare(x.Name, y.Name) })
	for subject, e := range a.mapper.Events() {
		w.Events = append(w.Events, WorldEvent{Subject: subject, At: e.At, Data: e.Data})
	}
	slices.SortFunc(w.Events, func(x, y WorldEvent) int { return y.At.Compare(x.At) })
	if len(w.Events) > MaxWorldEvents {
		w.Events = w.Events[:MaxWorldEvents]
	}
	a.smu.Lock()
	w.Direct, w.Computed = maps.Clone(a.direct), maps.Clone(a.computed)
	if len(a.problems) > 0 {
		w.Problems = maps.Clone(a.problems)
	}
	a.smu.Unlock()
	return w
}

// ComputedFields names the status fields computed from states and events.
func (a *Assistant) ComputedFields() []string { return a.mapper.Fields() }

// State records a Pulse state change: the brain gets it (when it runs), and
// the computed status is updated.
// Whether the state is active is guessed from the value (set by hand: the
// playground, wisp chat); Pulse's feed says it (FeedState).
func (a *Assistant) State(ctx context.Context, name string, value any, at time.Time) error {
	return a.FeedState(ctx, name, value, activeValue(value), at)
}

// activeValue guesses whether a state set by hand is active: any value but
// nil, false and "".
func activeValue(v any) bool { return v != nil && v != false && v != "" }

// FeedState records a Pulse state change with Pulse's own active flag: a
// state that has ended (expired, cleared) is not active even when it keeps
// a value, such as {"place": null}.
func (a *Assistant) FeedState(ctx context.Context, name string, value any, active bool, at time.Time) error {
	old := a.mapper.States()[name]
	a.mapper.SetState(name, status.State{Value: value, Active: active, Since: at})
	if b := a.Brain(); b != nil {
		b.OnState(brain.State{Name: name, Value: status.Text(old.Value)}, brain.State{Name: name, Value: status.Text(value), Since: at})
	}
	return a.refresh(ctx)
}

// SeedState sets a Pulse state's value as read at start: the computed
// status is updated, and the brain, which watches changes, is not woken.
func (a *Assistant) SeedState(ctx context.Context, name string, value any, active bool, at time.Time) error {
	a.mapper.SetState(name, status.State{Value: value, Active: active, Since: at})
	return a.refresh(ctx)
}

// Event records a Pulse event: the brain gets it (when it runs), and the
// computed status is updated.
func (a *Assistant) Event(ctx context.Context, id, subject string, data map[string]any, at time.Time) error {
	a.mapper.AddEvent(subject, status.Event{Data: data, At: at})
	if b := a.Brain(); b != nil {
		b.OnEvent(brain.Event{ID: id, Subject: subject, At: at, Data: data})
	}
	return a.refresh(ctx)
}

// refresh computes the status again and gives the Front a changed one.
// Problems are recorded once, when they change.
func (a *Assistant) refresh(ctx context.Context) error {
	if !a.mapper.Computed() {
		return nil
	}
	a.rmu.Lock()
	defer a.rmu.Unlock()
	st, problems := a.mapper.Status()
	a.smu.Lock()
	for f, p := range problems {
		if a.problems[f] != p {
			a.sink.Emit(trace.Item{ID: trace.NewID(time.Now()), TS: time.Now(), Trace: a.Operator.ID, Type: "status.problem",
				Actor: trace.Actor{Kind: trace.ActorFront}, Data: map[string]any{"field": f, "error": p}})
		}
	}
	a.problems = problems
	if st.Equal(a.computed) {
		a.smu.Unlock()
		return nil
	}
	a.computed = st
	in := front.Input{Status: a.merged()}
	a.smu.Unlock()
	_, err := a.handler.Handle(ctx, in)
	return err
}

// startStatus warms the Front's session (so the first message doesn't wait
// for it) and computes the status; then, each minute, it computes the
// status again for the expressions that read the time and replaces a Front
// session that has been idle for its settings' session_idle with a warm one.
func (a *Assistant) startStatus(ctx context.Context) {
	tctx, stop := context.WithCancel(context.WithoutCancel(ctx))
	a.stopTick, a.ticked = stop, make(chan struct{})
	go func() {
		defer close(a.ticked)
		if err := a.front.Warm(tctx); err != nil {
			a.warn("front warm-up", err)
		}
		a.warn("status refresh", a.refresh(tctx))
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-tctx.Done():
				return
			case <-t.C:
				a.warn("status refresh", a.refresh(tctx))
				if a.keep {
					continue
				}
				if _, err := a.front.Recycle(tctx); err != nil {
					a.warn("front session recycle", err)
				}
			}
		}
	}()
}

func (a *Assistant) warn(what string, err error) {
	if err != nil && a.logger != nil && !errors.Is(err, context.Canceled) {
		a.logger.Warn(what, "operator", a.Operator.ID, "err", err)
	}
}

// Brain returns the brain, or nil when it does not run.
// Front returns the assistant's Front.
func (a *Assistant) Front() *front.Front { return a.front }

func (a *Assistant) Brain() *brain.Supervisor {
	if a.hub == nil {
		return nil
	}
	return a.hub.Brain()
}

// Close stops the assistant and removes the brain's container.
func (a *Assistant) Close() error {
	// First: the tick may wait for the Front, which a turn about notes holds.
	if a.cancel != nil {
		a.cancel()
	}
	if a.stopTick != nil {
		a.stopTick()
		<-a.ticked
	}
	if a.hub == nil {
		return a.front.Close()
	}
	<-a.done
	err := a.hub.Close()
	return errors.Join(err, a.stopEng())
}

// ErrNoCredential reports that no Claude Code credential is configured.
var ErrNoCredential = errors.New("the brain needs a CLAUDE_CODE_OAUTH_TOKEN (claude setup-token) or ANTHROPIC_API_KEY secret or environment variable")

// Credential returns the brain's credential: CLAUDE_CODE_OAUTH_TOKEN
// (claude setup-token), else ANTHROPIC_API_KEY, else ErrNoCredential. A
// stored one that does not open (check) is an error, so that no other takes
// its place; the API key is not looked at when there is a token.
func Credential(lookup Lookup, check SecretCheck) (settings.Auth, error) {
	const token, key = "CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_API_KEY" //nolint:gosec // names, not credentials
	if err := opens(check, token); err != nil {
		return settings.Auth{}, err
	}
	if v := lookup(token); v != "" {
		return settings.Auth{OAuthToken: v}, nil
	}
	if err := opens(check, key); err != nil {
		return settings.Auth{}, err
	}
	if v := lookup(key); v != "" {
		return settings.Auth{APIKey: v}, nil
	}
	return settings.Auth{}, ErrNoCredential
}

// opens reports the stored secret name not opening, or not being read.
func opens(check SecretCheck, name string) error {
	if check == nil {
		return nil
	}
	err := check(name)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, secrets.ErrRead):
		return fmt.Errorf("the stored secret %s could not be checked: %w", name, err)
	}
	return fmt.Errorf("the stored secret %s does not open (set it again, or delete it): %w", name, err)
}

// HostAuth returns the credential of the claude runs on wisp's host (the
// Front, the memory dreams and the stock-line writer): the brain's
// (Credential), but only the API key with bare, which reads no other. With
// none configured it is zero, and claude uses its own environment and login.
func HostAuth(lookup Lookup, check SecretCheck, bare bool) func() (settings.Auth, error) {
	return func() (settings.Auth, error) {
		if lookup == nil {
			return settings.Auth{}, nil
		}
		if bare {
			const key = "ANTHROPIC_API_KEY"
			if err := opens(check, key); err != nil {
				return settings.Auth{}, err
			}
			return settings.Auth{APIKey: lookup(key)}, nil
		}
		auth, err := Credential(lookup, check)
		if errors.Is(err, ErrNoCredential) {
			return auth, nil
		}
		return auth, err
	}
}

// StartContainer starts the brain's container and returns an engine whose
// sessions run in it, with the MCP servers the brain section names, and a
// function that removes the container. Everything the servers need is
// resolved before the container starts.
func StartContainer(ctx context.Context, d setup.Data, lookup Lookup, check SecretCheck) (brain.Engine, func() error, error) {
	return startContainer(ctx, d, lookup, check, "", nil)
}

// startContainer is StartContainer with /work on volume when it is set; log
// (nil: none) gets the engine's warnings.
func startContainer(ctx context.Context, d setup.Data, lookup Lookup, check SecretCheck, volume string, log *slog.Logger) (brain.Engine, func() error, error) {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	st := d.Brain
	if st.Image == "" {
		return nil, nil, errors.New("the setup's brain section has no image (make brain-image builds one)")
	}
	auth, err := Credential(lookup, check)
	if err != nil {
		return nil, nil, err
	}
	servers, err := d.MCP.Profile(st.MCP, lookup)
	if err != nil {
		return nil, nil, err
	}
	opts := append(containerLimits().startOptions(), hostexec.WithRunArgs("--label", ContainerLabel+"="+containerOwner()))
	if volume != "" {
		opts = append(opts, hostexec.WithVolume(volume+":/work"))
	}
	eng, err := newContainerEngine(ctx, log, func(ctx context.Context) (*hostexec.Host, error) {
		return runContainer(ctx, st.Image, opts, log)
	}, func(host *hostexec.Host) brain.Engine {
		return brainclaude.New(brainclaude.Config{Host: host, WorkRoot: "/work", Auth: auth, Profile: servers, MaxTurns: st.MaxTurns, Log: log})
	})
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %w", ErrBrainContainer, err)
	}
	return eng, eng.Close, nil
}

// ContainerLabel marks the brain containers wisp starts; its value names the
// wisp that started them (SetContainerOwner), so a wisp starting again can
// remove those it left behind (RemoveStaleContainers).
const ContainerLabel = "wisp.brain.owner"

var owner struct {
	sync.Mutex
	id string
}

// SetContainerOwner names this wisp in its brain containers' label: its
// database's path, say. Call it once at start, before any brain starts.
func SetContainerOwner(id string) {
	owner.Lock()
	owner.id = id
	owner.Unlock()
	swept.Lock()
	defer swept.Unlock()
	swept.done, swept.failed = false, time.Time{}
}

// unknownOwner labels the containers of a process that didn't name itself.
const unknownOwner = "unknown"

func containerOwner() string {
	owner.Lock()
	defer owner.Unlock()
	if owner.id == "" {
		return unknownOwner
	}
	return owner.id
}

// staleTimeout bounds RemoveStaleContainers, so a docker that hangs doesn't
// hold up the start.
var staleTimeout = 30 * time.Second // a variable for the tests

// RemoveStaleContainers removes the brain containers an earlier run of this
// wisp (the same owner) left behind: a crash or a kill skips the removal on
// shutdown. This process's own are left alone. It returns how many it
// removed. It gives up after 30 s; the error then wraps
// context.DeadlineExceeded.
func RemoveStaleContainers(ctx context.Context) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, staleTimeout)
	defer cancel()
	docker := func(args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, "docker", args...) //nolint:gosec // fixed program; the owner and the ids are arguments, no shell
		cmd.WaitDelay = time.Second                        // a child of docker may keep the pipe open
		out, err := cmd.Output()
		if err != nil && ctx.Err() != nil {
			err = ctx.Err()
		}
		return out, err
	}
	out, err := docker("ps", "-a", "--filter", "label="+ContainerLabel+"="+containerOwner(),
		"--format", `{{.ID}} {{.Label "`+startLabel+`"}}`)
	if err != nil {
		return 0, fmt.Errorf("list brain containers: %w", err)
	}
	var ids []string
	for line := range strings.Lines(string(out)) {
		f := strings.Fields(line)
		if len(f) == 0 || len(f) > 1 && strings.HasPrefix(f[1], processID+".") {
			continue
		}
		ids = append(ids, f[0])
	}
	if len(ids) == 0 {
		return 0, nil
	}
	if _, err := docker(append([]string{"rm", "-f"}, ids...)...); err != nil {
		return 0, fmt.Errorf("remove brain containers: %w", err)
	}
	return len(ids), nil
}

// usableMCP returns the named MCP servers that can be given to a launch,
// and a problem for each one left out.
func usableMCP(d setup.Data, names []string, lookup Lookup) (keep, skipped []string) {
	if lookup == nil {
		lookup = func(string) string { return "" }
	}
	for _, name := range names {
		if _, err := d.MCP.Profile([]string{name}, lookup); err != nil {
			skipped = append(skipped, err.Error())
			continue
		}
		keep = append(keep, name)
	}
	return keep, skipped
}
