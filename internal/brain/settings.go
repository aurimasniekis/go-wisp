package brain

import (
	"errors"
	"fmt"
	"time"
)

// Settings is the setup's brain section ("Setup" in docs/brain.md).
type Settings struct {
	// Model is the sessions' model ("sonnet", or a full model id).
	Model string `yaml:"model" json:"model,omitempty"`
	// Image is the container image sessions run in. The brain does not run
	// without one: a session has every tool and no permission prompts, so
	// the container is its only sandbox.
	Image string `yaml:"image" json:"image,omitempty"`
	// MaxTurns bounds the tool-use steps of one turn; 0 means 40.
	MaxTurns int `yaml:"max_turns" json:"max_turns,omitempty"`
	// TurnTimeout bounds one turn; 0 means 10 minutes.
	TurnTimeout time.Duration `yaml:"turn_timeout" json:"turn_timeout,omitempty"`
	// AskWait is how long a question waits, by urgency (low, normal,
	// high); DefaultAskWait fills the urgencies it leaves out.
	AskWait map[string]time.Duration `yaml:"ask_wait" json:"ask_wait,omitempty"`
	// Routines start new sessions on a schedule, event or state change.
	Routines []Routine `yaml:"routines" json:"routines,omitempty"`
	// MCP names the servers of the setup's mcp section every session gets.
	MCP []string `yaml:"mcp" json:"mcp,omitempty"`
}

// Validate reports every inconsistency in st.
func (st Settings) Validate() error {
	errs := []error{checkAskWait(st.AskWait)}
	if st.MaxTurns < 0 {
		errs = append(errs, fmt.Errorf("brain: max_turns %d is negative", st.MaxTurns))
	}
	if st.TurnTimeout < 0 {
		errs = append(errs, fmt.Errorf("brain: turn_timeout %s is negative", st.TurnTimeout))
	}
	ids := map[string]bool{}
	for _, r := range st.Routines {
		errs = append(errs, r.Check())
		if ids[r.ID] {
			errs = append(errs, fmt.Errorf("brain: routine %q is listed twice", r.ID))
		}
		ids[r.ID] = true
	}
	return errors.Join(errs...)
}
