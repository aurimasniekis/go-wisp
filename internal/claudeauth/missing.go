package claudeauth

import (
	"errors"
	"fmt"

	"github.com/aurimasniekis/go-x/claude/headless"
)

// What to tell the operator where there is no claude: wisp's public images
// leave Claude Code out.
const (
	MissingHost = "Claude Code is not installed: there is no claude executable on wisp's PATH. " +
		"wisp's public image leaves it out: build one that adds it with deploy/wisp.Dockerfile (docs/container.md)"
	MissingBrain = "Claude Code is not in the brain's image: build one that adds it with deploy/brain.Dockerfile " +
		"(docs/container.md) and set the setup's brain.image to it"
)

// Explain puts fix, MissingHost or MissingBrain, before an error that says
// claude was not found; it returns any other error as it is.
func Explain(err error, fix string) error {
	if errors.Is(err, headless.ErrNotFound) {
		return fmt.Errorf("%s: %w", fix, err)
	}
	return err
}
