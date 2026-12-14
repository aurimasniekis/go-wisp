// Package assistant runs one operator's assistant from the stored setup:
// the Front, and the brain behind it through the hub when the setup names a
// brain image. `wisp chat` and the console's playground both run it.
package assistant

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/aurimasniekis/go-x/claude/settings"
	"github.com/aurimasniekis/go-x/hostexec"

	"github.com/aurimasniekis/go-wisp/internal/brain"
	brainclaude "github.com/aurimasniekis/go-wisp/internal/brain/claude"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/front/claude"
	"github.com/aurimasniekis/go-wisp/internal/hub"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/prompts"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

// Lookup returns a secret's value by name: from the secrets store, else
// from the environment. Values are never printed or logged.
type Lookup func(name string) string

// Options configure Start.
type Options struct {
	// Operator is the operator's id; empty means the first.
	Operator string
	// Sink receives the items (a conversation tracker in front of the
	// database).
	Sink trace.Sink
	// Brain runs the brain when the setup names its image.
	Brain bool
	// Deliver receives the output of the turns the brain's notes cause.
	Deliver func(front.Output)
	// Lookup resolves the brain's credential and the MCP servers' secrets.
	Lookup Lookup
	// StartBrain starts the brain's engine; StartContainer when nil.
	StartBrain func(ctx context.Context, d setup.Data, lookup Lookup) (brain.Engine, func() error, error)
	// FrontStart starts the Front's sessions; Claude Code when nil.
	FrontStart front.StartFunc
	Log        *slog.Logger
}

// Assistant is one operator's running assistant.
type Assistant struct {
	Data     setup.Data
	Catalog  front.Catalog
	Persona  persona.Persona
	Operator persona.Operator
	Location *time.Location

	handler interface {
		Handle(ctx context.Context, in front.Input) (front.Output, error)
	}
	hub     *hub.Hub
	front   *front.Front
	cancel  context.CancelFunc
	done    chan struct{}
	stopEng func() error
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
		o.FrontStart = claude.Starter(claude.Config{Bare: c.Settings.Bare, MaxBudgetUSD: c.Settings.MaxBudgetUSD})
	}
	a := &Assistant{Data: d, Catalog: c, Persona: p, Operator: op, Location: loc}
	fcfg := front.Config{Catalog: c, Persona: p, Operator: op, Sink: o.Sink, Start: o.FrontStart}
	if !o.Brain || d.Brain.Image == "" {
		f, err := front.New(fcfg)
		if err != nil {
			return nil, err
		}
		a.handler, a.front = f, f
		return a, nil
	}
	if o.Deliver == nil {
		return nil, errors.New("assistant: the brain needs Deliver")
	}
	start := o.StartBrain
	if start == nil {
		start = StartContainer
	}
	eng, stop, err := start(ctx, d, o.Lookup)
	if err != nil {
		return nil, fmt.Errorf("brain: %w", err)
	}
	h, err := hub.New(hub.Config{Front: fcfg, Deliver: o.Deliver, Log: o.Log,
		Brain: brain.Config{Engine: eng, Model: d.Brain.Model, Location: loc, TurnTimeout: d.Brain.TurnTimeout,
			AskWait: d.Brain.AskWait, Routines: d.Brain.Routines, Prompt: d.BrainPrompt, PromptRef: d.Prompts[prompts.Brain]}})
	if err != nil {
		_ = stop()
		return nil, err
	}
	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	a.handler, a.hub, a.cancel, a.done, a.stopEng = h, h, cancel, make(chan struct{}), stop
	go func() { defer close(a.done); h.Run(runCtx) }()
	return a, nil
}

// Handle runs a turn.
func (a *Assistant) Handle(ctx context.Context, in front.Input) (front.Output, error) {
	return a.handler.Handle(ctx, in)
}

// Brain returns the brain, or nil when it does not run.
func (a *Assistant) Brain() *brain.Supervisor {
	if a.hub == nil {
		return nil
	}
	return a.hub.Brain()
}

// Close stops the assistant and removes the brain's container.
func (a *Assistant) Close() error {
	if a.hub == nil {
		return a.front.Close()
	}
	a.cancel()
	<-a.done
	err := a.hub.Close()
	return errors.Join(err, a.stopEng())
}

// Credential returns the brain's credential: CLAUDE_CODE_OAUTH_TOKEN
// (claude setup-token), else ANTHROPIC_API_KEY.
func Credential(lookup Lookup) (settings.Auth, error) {
	if v := lookup("CLAUDE_CODE_OAUTH_TOKEN"); v != "" {
		return settings.Auth{OAuthToken: v}, nil
	}
	if v := lookup("ANTHROPIC_API_KEY"); v != "" {
		return settings.Auth{APIKey: v}, nil
	}
	return settings.Auth{}, errors.New("the brain needs a CLAUDE_CODE_OAUTH_TOKEN (claude setup-token) or ANTHROPIC_API_KEY secret or environment variable")
}

// StartContainer starts the brain's container and returns an engine whose
// sessions run in it, with the MCP servers the brain section names, and a
// function that removes the container. Everything the servers need is
// resolved before the container starts.
func StartContainer(ctx context.Context, d setup.Data, lookup Lookup) (brain.Engine, func() error, error) {
	st := d.Brain
	if st.Image == "" {
		return nil, nil, errors.New("the setup's brain section has no image (make brain-image builds one)")
	}
	auth, err := Credential(lookup)
	if err != nil {
		return nil, nil, err
	}
	servers, err := d.MCP.Profile(st.MCP, lookup)
	if err != nil {
		return nil, nil, err
	}
	host, err := hostexec.StartContainer(ctx, hostexec.EngineDocker, st.Image)
	if err != nil {
		return nil, nil, fmt.Errorf("brain container: %w", err)
	}
	eng := brainclaude.New(brainclaude.Config{Host: host, WorkRoot: "/work", Auth: auth, Profile: servers, MaxTurns: st.MaxTurns})
	return eng, host.Close, nil
}
