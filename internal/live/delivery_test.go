package live_test

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/config"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/live"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/setup"
)

// parts is a gateway that sends a delivery in two parts and, like Telegram's
// client, not the second once the delivery's context has ended.
type parts struct {
	// half gets a value once the first part of a delivery is out; the second
	// waits for let.
	half chan struct{}
	let  chan struct{}
	mu   sync.Mutex
	sent int
}

func newParts() *parts {
	return &parts{half: make(chan struct{}, 8), let: make(chan struct{})}
}

func (p *parts) Channel() string { return "telegram" }

func (p *parts) Deliver(ctx context.Context, _ persona.Operator, _ front.Delivery, _ string) error {
	p.add()
	p.half <- struct{}{}
	<-p.let
	if err := ctx.Err(); err != nil {
		return err
	}
	p.add()
	return nil
}

func (p *parts) add() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.sent++
}

func (p *parts) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.sent
}

// TestStopWhileDeliveringResumed: the reply to a message the restart cut is
// sent to the end though wisp is told to stop again meanwhile.
func TestStopWhileDeliveringResumed(t *testing.T) {
	db := startDB(t, "me")
	sess := newThinker()
	w := runWisp(t, db, sess, nil)
	var said sync.WaitGroup
	said.Go(func() { say(w, "tg-1") })
	<-sess.thinking
	w.stop(t)
	within(t, "the turn", said.Wait)

	g := newParts()
	w = newWisp(t, db, reminder{}, nil)
	w.AddGateway(g)
	// As cmd/wisp starts them: what was cut is answered on the manager's own
	// context.
	if err := w.Ensure(); err != nil {
		t.Fatal(err)
	}
	within(t, "the first part", func() { <-g.half })
	stopped := make(chan struct{})
	go func() { defer close(stopped); w.stop(t) }()
	time.Sleep(200 * time.Millisecond)
	close(g.let)
	<-stopped
	if n := g.count(); n != 2 {
		t.Errorf("%d parts sent, want 2", n)
	}
	answeredOnce(t, db, 0)
}

// TestChangeMidTurn: a setup change while the Front answers does not lose the
// reply, unless the change took away who it was for.
func TestChangeMidTurn(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(o persona.Operator) config.Write
		want   int
	}{
		{name: "something else", want: 1},
		{name: "the operator is removed", change: func(o persona.Operator) config.Write {
			return config.Write{Kind: setup.KindOperator, ID: o.ID, Delete: true}
		}},
		{name: "the operator has another account", change: func(o persona.Operator) config.Write {
			o.Telegram = "@somebody_else"
			doc, _ := json.Marshal(o)
			return config.Write{Kind: setup.KindOperator, ID: o.ID, Doc: doc}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			db := startDB(t, "kim", "me")
			sess := newThinker()
			w := runWisp(t, db, sess, nil)
			var said sync.WaitGroup
			said.Go(func() { say(w, "tg-1") })
			<-sess.thinking
			if c.change != nil {
				stores := setup.NewStores(db)
				d, err := setup.Load(t.Context(), db)
				if err != nil {
					t.Fatal(err)
				}
				for _, o := range d.Operators {
					if o.ID != "me" {
						continue
					}
					if _, err := stores.Config.Apply(t.Context(), "test", c.change(o)); err != nil {
						t.Fatal(err)
					}
				}
			}
			changed := make(chan struct{})
			go func() { defer close(changed); w.Changed(context.Background()) }()
			time.Sleep(100 * time.Millisecond) // it waits for the turn
			close(sess.let)
			within(t, "the turn", said.Wait)
			within(t, "the change", func() { <-changed })
			if got := w.delivered(); len(got) != c.want {
				t.Errorf("delivered %+v, want %d", got, c.want)
			}
		})
	}
}

// hanging is a gateway whose deliveries end when it is let go, whatever their
// context says.
type hanging struct {
	called chan struct{}
	let    chan struct{}
}

func (h hanging) Channel() string { return "telegram" }

func (h hanging) Deliver(context.Context, persona.Operator, front.Delivery, string) error {
	h.called <- struct{}{}
	<-h.let
	return nil
}

// TestDrainOnce: a stop drains, closes the gateways and then closes the
// assistants, which drain again: it waits for a delivery that hangs once.
func TestDrainOnce(t *testing.T) {
	const limit = time.Second
	defer live.SetTurnWait(limit)()
	db := startDB(t, "me")
	h := hanging{called: make(chan struct{}, 1), let: make(chan struct{})}
	w := runWisp(t, db, reminder{}, nil)
	w.AddGateway(h)
	var said sync.WaitGroup
	said.Go(func() { say(w, "tg-1") })
	defer said.Wait()
	defer close(h.let)
	within(t, "the delivery", func() { <-h.called })
	start := time.Now()
	w.Drain()
	w.stop(t)
	if d := time.Since(start); d < limit || d > limit*3/2 {
		t.Errorf("stopping took %v, want %v", d, limit)
	}
}
