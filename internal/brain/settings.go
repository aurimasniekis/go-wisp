package brain

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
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
	// MCP names the servers of the setup's mcp section every session gets:
	// those marked for the brain (tools.ForBrain), worked out when the setup
	// is read. A setup file may still list them here.
	MCP []string `yaml:"mcp" json:"-"`
	// Workers are the repositories workers may start in and the
	// permission rules every worker gets; a change applies to the next
	// worker.
	Workers WorkerSettings `yaml:"workers" json:"workers,omitzero"`
}

// WorkerSettings is the brain settings' workers section.
type WorkerSettings struct {
	// Repos are the repositories a session may start a worker in, by name:
	// an absolute path on the server, cloned when it is a git repository
	// and copied otherwise.
	Repos map[string]string `yaml:"repos" json:"repos,omitempty"`
	// Allow are permission rules every worker gets, such as
	// "Bash(go test:*)"; anything else outside its directory asks the
	// operator.
	Allow []string `yaml:"allow" json:"allow,omitempty"`
	// Model is the workers' model: an alias ("opus") or a full model id.
	// Empty is DefaultWorkerModel.
	Model string `yaml:"model,omitempty" json:"model,omitempty"`
}

// DefaultWorkerModel is the workers' model when the settings name none.
const DefaultWorkerModel = "claude-opus-5-5"

// ModelOrDefault is w's model, or DefaultWorkerModel.
func (w WorkerSettings) ModelOrDefault() string {
	if strings.TrimSpace(w.Model) == "" {
		return DefaultWorkerModel
	}
	return strings.TrimSpace(w.Model)
}

// Check reports every problem in w.
func (w WorkerSettings) Check() error {
	var errs []error
	for name, path := range w.Repos {
		if name == "" || strings.ContainsAny(name, " \t/") {
			errs = append(errs, fmt.Errorf("brain: workers.repos: %q is not a name (no spaces or slashes)", name))
		}
		if !filepath.IsAbs(path) {
			errs = append(errs, fmt.Errorf("brain: workers.repos.%s: %q is not an absolute path", name, path))
		}
	}
	for _, r := range w.Allow {
		if strings.TrimSpace(r) == "" {
			errs = append(errs, errors.New("brain: workers.allow has an empty rule"))
		}
	}
	return errors.Join(errs...)
}

// Validate reports every inconsistency in st.
func (st Settings) Validate() error {
	errs := []error{checkAskWait(st.AskWait), st.Workers.Check()}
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
