package main

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/aurimasniekis/go-x/claude/settings"
	"github.com/aurimasniekis/go-x/hostexec"

	"github.com/aurimasniekis/go-wisp/internal/brain"
	brainclaude "github.com/aurimasniekis/go-wisp/internal/brain/claude"
	"github.com/aurimasniekis/go-wisp/internal/setup"
)

// credential returns the brain's credential from the environment:
// CLAUDE_CODE_OAUTH_TOKEN (claude setup-token) or else ANTHROPIC_API_KEY.
// Its value is never printed or logged.
func credential() (settings.Auth, error) {
	if v := os.Getenv("CLAUDE_CODE_OAUTH_TOKEN"); v != "" {
		return settings.Auth{OAuthToken: v}, nil
	}
	if v := os.Getenv("ANTHROPIC_API_KEY"); v != "" {
		return settings.Auth{APIKey: v}, nil
	}
	return settings.Auth{}, errors.New("the brain needs CLAUDE_CODE_OAUTH_TOKEN (claude setup-token) or ANTHROPIC_API_KEY in the environment")
}

// startBrain starts the brain's container and returns an engine whose
// sessions run in it, with the MCP servers the brain section names, and a
// function that removes the container. Everything the servers need from the
// environment is checked before the container starts.
func startBrain(ctx context.Context, d setup.Data) (brain.Engine, func() error, error) {
	st := d.Brain
	if st.Image == "" {
		return nil, nil, errors.New("the setup's brain section has no image (make brain-image builds one)")
	}
	auth, err := credential()
	if err != nil {
		return nil, nil, err
	}
	servers, err := d.MCP.Profile(st.MCP, os.Getenv)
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
