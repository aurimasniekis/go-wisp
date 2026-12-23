package claude

import (
	"context"

	"github.com/aurimasniekis/go-x/claude/headless"
)

// Watcher returns what a turn of ctx does with each message claude writes,
// for a test on a fake clock, which a process can't share.
func Watcher(ctx context.Context) func(headless.Message) {
	l := &life{ctx: ctx}
	return l.see
}
