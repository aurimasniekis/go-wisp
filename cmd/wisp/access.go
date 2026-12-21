package main

import (
	"github.com/aurimasniekis/go-x/claude/settings"

	"github.com/aurimasniekis/go-wisp/internal/assistant"
	"github.com/aurimasniekis/go-wisp/internal/playground"
	"github.com/aurimasniekis/go-wisp/internal/worker"
)

// secretAccess is how what serve starts reads secrets: the lookup, and the
// check that keeps a stored credential that does not open from being replaced.
// Each of them takes both from here.
type secretAccess struct {
	lookup assistant.Lookup
	check  assistant.SecretCheck
}

func (s secretAccess) workers(c worker.Config) worker.Config {
	c.Auth = func() (settings.Auth, error) { return assistant.Credential(s.lookup, s.check) }
	return c
}

func (s secretAccess) telegram(p telegramParts) telegramParts {
	p.Lookup, p.SecretCheck = s.lookup, s.check
	return p
}

func (s secretAccess) playground(c playground.Config) playground.Config {
	c.Lookup, c.SecretCheck = s.lookup, s.check
	return c
}
