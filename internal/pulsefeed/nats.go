package pulsefeed

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/aurimasniekis/go-pulse/pkg/pulse"
	"github.com/aurimasniekis/go-pulse/pkg/pulse/envelope"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// NATS is where and how to reach Pulse.
type NATS struct {
	// URL is Pulse's NATS address: tls://pulse.example.com:4222.
	URL string
	// Creds is the client's .creds content.
	Creds []byte
	// API is pulsed's HTTPS address, which serves the keys that sign state
	// changes (GET /api/v1/state-keys, no token).
	API string
	// Name is the connection's name in Pulse's dashboard.
	Name string
	Log  *slog.Logger
}

// Connect returns a Config.Connect that dials Pulse over NATS.
func Connect(n NATS) func(ctx context.Context) (Source, error) {
	return func(ctx context.Context) (Source, error) {
		if n.Log == nil {
			n.Log = slog.New(slog.DiscardHandler)
		}
		creds, err := Creds(n.Creds)
		if err != nil {
			return nil, err
		}
		c, err := pulse.Connect(n.URL, pulse.WithCreds(creds), pulse.WithName(n.Name), pulse.WithSource(n.Name),
			pulse.WithNATSOptions(nats.MaxReconnects(-1), nats.ReconnectWait(2*time.Second)))
		if err != nil {
			return nil, err
		}
		keys := func(ctx context.Context) ([]pulse.StateKey, error) { return pulse.FetchStateKeys(ctx, nil, n.API) }
		return &natsSource{c: c, keys: keys, log: n.Log}, nil
	}
}

type natsSource struct {
	c    *pulse.Client
	keys func(ctx context.Context) ([]pulse.StateKey, error)
	log  *slog.Logger
}

func (s *natsSource) Connected() bool { return s.c.Conn().IsConnected() }

func (s *natsSource) Close() { s.c.Close() }

func (s *natsSource) Publish(ctx context.Context, subject, typ string, data any) error {
	_, err := s.c.Publish(ctx, subject, typ, data)
	return err
}

func (s *natsSource) Follow(ctx context.Context, subject string, fn func(Event)) error {
	sub, err := s.c.Subscribe(ctx, subject, func(_ context.Context, e pulse.Event) error {
		fn(fromEnvelope(e))
		return nil
	}, pulse.OnlyNew(), pulse.StateKeysFunc(s.keys), pulse.OnError(func(e pulse.Event, err error) {
		s.log.Warn("pulse feed: event dropped", "subject", e.Subject, "err", err)
	}))
	if err != nil {
		return fmt.Errorf("subscribe %s: %w", subject, err)
	}
	defer sub.Stop()
	closed := s.c.Conn().StatusChanged(nats.CLOSED)
	select {
	case <-ctx.Done():
		return nil
	case <-sub.Closed():
		return errors.New("the subscription closed")
	case <-closed:
		return errors.New("the connection closed")
	}
}

// States reads the latest change event of every state the credentials may
// read, verified like the subscription's.
func (s *natsSource) States(ctx context.Context) ([]Change, error) {
	keys, err := s.keys(ctx)
	if err != nil {
		return nil, fmt.Errorf("state keys: %w", err)
	}
	cons, err := s.c.JetStream().OrderedConsumer(ctx, pulse.DefaultStream, jetstream.OrderedConsumerConfig{
		FilterSubjects: []string{StatePrefix + ">"}, DeliverPolicy: jetstream.DeliverLastPerSubjectPolicy})
	if err != nil {
		return nil, err
	}
	var out []Change
	for {
		batch, err := cons.FetchNoWait(256)
		if err != nil {
			return nil, err
		}
		n := 0
		for m := range batch.Messages() {
			n++
			msg := &nats.Msg{Subject: m.Subject(), Header: m.Headers(), Data: m.Data()}
			if err := pulse.VerifyStateChange(msg, keys); err != nil {
				s.log.Warn("pulse feed: state change not verified", "subject", m.Subject(), "err", err)
				continue
			}
			var c Change
			if err := json.Unmarshal(m.Data(), &c); err != nil || c.Name == "" {
				continue
			}
			out = append(out, c)
		}
		if err := batch.Error(); err != nil {
			return nil, err
		}
		if n == 0 {
			return out, nil
		}
	}
}

// fromEnvelope is a Pulse event as the feed passes it on.
func fromEnvelope(e envelope.Event) Event {
	out := Event{ID: e.ID, Subject: e.Subject, Data: e.Data, At: e.StreamTime}
	if out.At.IsZero() {
		out.At = e.Time
	}
	if StateName(e.Subject) != "" {
		var c Change
		if json.Unmarshal(e.Data, &c) == nil && c.Name != "" {
			out.Change = &c
		}
	}
	return out
}
