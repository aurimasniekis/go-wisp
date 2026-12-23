package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-wisp/internal/front"
)

type failedTurn struct{}

func (failedTurn) Handle(context.Context, front.Input) (front.Output, error) {
	return front.Output{Deliveries: []front.Delivery{{Kind: front.KindReply, Target: "telegram_chat", Text: "I didn't do that."}},
			Tasks:    []front.Task{{Thread: "J1", New: true, Text: "buy milk"}},
			Problems: []string{"task refused: unknown thread"}},
		errors.New("RAW")
}

// The terminal prints a failed turn's line too, with the job it started and
// what was refused, and keeps the error.
func TestChatPrintsTheLineOfAFailedTurn(t *testing.T) {
	var out strings.Builder
	ch := &chat{h: failedTurn{}, out: &out, source: "telegram_chat"}
	_, err := ch.line(t.Context(), "book a table")
	if err == nil {
		t.Fatalf("out %q, no error", out.String())
	}
	for _, want := range []string{"I didn't do that.", "[task: new job J1] buy milk", "task refused: unknown thread"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("out %q, without %q", out.String(), want)
		}
	}
}
