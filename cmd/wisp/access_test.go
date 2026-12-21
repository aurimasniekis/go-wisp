package main

import (
	"errors"
	"testing"

	"github.com/aurimasniekis/go-wisp/internal/playground"
	"github.com/aurimasniekis/go-wisp/internal/worker"
)

// TestSecretAccess: the workers, Telegram and the playground each get the
// lookup and the secret check.
func TestSecretAccess(t *testing.T) {
	broken := errors.New("wrong key")
	s := secretAccess{lookup: func(name string) string { return "value of " + name }, check: func(string) error { return broken }}

	if _, err := s.workers(worker.Config{}).Auth(); !errors.Is(err, broken) {
		t.Errorf("workers: %v", err)
	}
	tg, pg := s.telegram(telegramParts{}), s.playground(playground.Config{})
	for name, got := range map[string]secretAccess{
		"telegram":   {lookup: tg.Lookup, check: tg.SecretCheck},
		"playground": {lookup: pg.Lookup, check: pg.SecretCheck},
	} {
		if got.lookup == nil || got.lookup("X") != "value of X" {
			t.Errorf("%s: no lookup", name)
		}
		if got.check == nil || !errors.Is(got.check("X"), broken) {
			t.Errorf("%s: no secret check", name)
		}
	}
}
