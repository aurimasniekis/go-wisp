package claudeauth

import (
	"errors"
	"fmt"

	"github.com/aurimasniekis/go-x/claude/headless"
)

// What to tell the operator where claude does not start: wisp's public images
// leave Claude Code out. An exit status of 127 reads the same as a missing
// executable, so the text names both.
const (
	MissingHost = "Claude Code is not installed or can't run: wisp found no working claude executable on its PATH. " +
		"wisp's public image leaves it out: build one that adds it with deploy/wisp.Dockerfile (docs/container.md)"
	MissingBrain = "Claude Code is not installed or can't run in the brain's image: build one that adds it with deploy/brain.Dockerfile " +
		"(docs/container.md) and set the setup's brain.image to it"
)

// ErrCredential says that the configured credential can't be had.
var ErrCredential = errors.New("credential")

// Explain puts fix, MissingHost or MissingBrain, before an error that says
// claude was not found or exited with status 127; it returns any other error as it is.
func Explain(err error, fix string) error {
	if errors.Is(err, headless.ErrNotFound) {
		return fmt.Errorf("%s: %w", fix, err)
	}
	return err
}
