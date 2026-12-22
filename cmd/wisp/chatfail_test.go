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
	return front.Output{Deliveries: []front.Delivery{{Kind: front.KindReply, Target: "telegram_chat", Text: "I didn't do that."}}},
		errors.New("RAW")
}

// The terminal prints a failed turn's line too, and keeps the error.
func TestChatPrintsTheLineOfAFailedTurn(t *testing.T) {
	var out strings.Builder
	ch := &chat{h: failedTurn{}, out: &out, source: "telegram_chat"}
	_, err := ch.line(t.Context(), "book a table")
	if err == nil || !strings.Contains(out.String(), "I didn't do that.") {
		t.Fatalf("out %q, err %v", out.String(), err)
	}
}
