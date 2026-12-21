package main

import (
	"log/slog"

	"github.com/aurimasniekis/go-x/claude/headless"

	"github.com/aurimasniekis/go-wisp/internal/api"
	"github.com/aurimasniekis/go-wisp/internal/assistant"
	"github.com/aurimasniekis/go-wisp/internal/memory"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/voice"
)

// hostClaude gives d what runs claude on wisp's host for the console, with
// the configured credential: the memory dreams and the stock-line writer.
// extra are more options of their runs (tests).
func hostClaude(d *api.Deps, conn *store.DB, lookup assistant.Lookup, check assistant.SecretCheck, log *slog.Logger, extra ...headless.Option) error {
	auth := assistant.HostAuth(lookup, check, false)
	d.LineWriter = voice.ClaudeWriter(voice.DefaultWriterModel, 1, auth, extra...)
	var err error
	d.Memory, err = memory.New(memory.Config{DB: conn, Auth: auth, Options: extra, Log: log.With("component", "memory")})
	return err
}
