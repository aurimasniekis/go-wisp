package main

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/aurimasniekis/go-x/hostexec"

	"github.com/aurimasniekis/go-wisp/internal/brain"
	brainclaude "github.com/aurimasniekis/go-wisp/internal/brain/claude"
)

// credentialEnv are the variables that can carry the brain's credential,
// in order of preference. Their values are never printed or logged.
var credentialEnv = []string{"CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_API_KEY"}

// startBrain starts the brain's container and returns an engine whose
// sessions run in it, and a function that removes the container.
func startBrain(ctx context.Context, st brain.Settings) (brain.Engine, func() error, error) {
	if st.Image == "" {
		return nil, nil, errors.New("the setup's brain section has no image (make brain-image builds one)")
	}
	env := map[string]string{}
	for _, name := range credentialEnv {
		if v := os.Getenv(name); v != "" {
			env[name] = v
			break
		}
	}
	if len(env) == 0 {
		return nil, nil, fmt.Errorf("the brain needs %s (claude setup-token) or %s in the environment", credentialEnv[0], credentialEnv[1])
	}
	host, err := hostexec.StartContainer(ctx, hostexec.EngineDocker, st.Image)
	if err != nil {
		return nil, nil, fmt.Errorf("brain container: %w", err)
	}
	eng := brainclaude.New(brainclaude.Config{Host: host, WorkRoot: "/work", Env: env, MaxTurns: st.MaxTurns})
	return eng, host.Close, nil
}
