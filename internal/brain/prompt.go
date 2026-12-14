package brain

import _ "embed"

// Prompt is the brain's instructions, appended to Claude Code's own system
// prompt.
//
//go:embed prompt.md
var Prompt string
