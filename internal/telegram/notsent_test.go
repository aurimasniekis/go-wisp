package telegram

import (
	"errors"
	"fmt"
	"testing"

	"github.com/aurimasniekis/go-wisp/internal/telegram/td"
)

func TestNotSent(t *testing.T) {
	refused := &td.Error{Code: 400, Message: "Chat not found"}
	for _, c := range []struct {
		name string
		err  error
		want bool
	}{
		{"no account", ErrNotResolved, true},
		{"no speech", fmt.Errorf("%w: %w", ErrNoVoiceNotes, errors.New("down")), true},
		{"closed before the request", td.ErrNotSent, true},
		{"refused", refused, true},
		{"closed while waiting", td.ErrClosed, false},
		{"dropped as TDLib closes", &td.Error{Code: 500, Message: "Request aborted"}, false},
		{"a later part", fmt.Errorf("%w: %w", errMaybeSent, refused), false},
		{"one of several files", errors.Join(refused, errMaybeSent), false},
		{"anything else", errors.New("timeout"), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := NotSent(c.err); got != c.want {
				t.Errorf("NotSent(%v) = %v", c.err, got)
			}
		})
	}
}
