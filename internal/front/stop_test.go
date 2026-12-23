package front_test

import (
	"context"
	"errors"
	"testing"

	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/setup"
)

// killed is a session that the stop takes down with an error of its own.
type killed struct{ stop context.CancelFunc }

func (k killed) Turn(context.Context, string) (front.Answer, error) {
	k.stop()
	return front.Answer{}, errors.New("signal: killed")
}

func (killed) Close() error { return nil }

// A stop that ends the session with another error is still a stop: the caller
// sees it, and the operator is told of no failure.
func TestStopEndsSessionWithAnotherError(t *testing.T) {
	t.Parallel()
	d := setup.Default()
	d.Operators = []persona.Operator{{ID: "me", Name: "Sam Example"}}
	cat, p, o, err := d.For("me")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	f, err := front.New(front.Config{Catalog: cat, Persona: p, Operator: o,
		Start: func(context.Context, string, string) (front.Session, error) { return killed{cancel}, nil }})
	if err != nil {
		t.Fatal(err)
	}
	out, err := f.Handle(ctx, front.Input{Msgs: []front.Msg{msg("a", "web_chat", "hi")}})
	if !errors.Is(err, context.Canceled) || len(out.Deliveries) != 0 {
		t.Errorf("err %v, deliveries %+v", err, out.Deliveries)
	}
}
