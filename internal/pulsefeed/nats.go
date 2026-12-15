package pulsefeed

import (
	"context"
	"crypto/rand"
	"encoding/hex"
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
			pulse.WithNATSOptions(nats.MaxReconnects(-1), nats.ReconnectWait(2*time.Second),
				// Asynchronous errors (a permission refused, a slow consumer) to the log, not stderr.
				nats.ErrorHandler(func(_ *nats.Conn, sub *nats.Subscription, err error) {
					subject := ""
					if sub != nil {
						subject = sub.Subject
					}
					n.Log.Warn("pulse feed: nats error", "subscription", subject, "err", err)
				})))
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
		if e.Subject == "" {
			// Not an event: the consumer's own trouble (missed heartbeats, a
			// stall); it recovers by itself.
			s.log.Warn("pulse feed: subscription trouble", "err", err)
			return
		}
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
//
// It reads with one plain pull consumer, never recreated: an ordered
// consumer recreates itself on every fetch and deletes the one before, which
// credentials that may not delete consumers turn into a permission violation
// each time (and a consumer left behind). This one is left to expire.
func (s *natsSource) States(ctx context.Context) ([]Change, error) {
	keys, err := s.keys(ctx)
	if err != nil {
		return nil, fmt.Errorf("state keys: %w", err)
	}
	cons, err := s.c.JetStream().CreateConsumer(ctx, pulse.DefaultStream, jetstream.ConsumerConfig{
		Name: statesConsumer(),
		// One FilterSubject, not FilterSubjects: the create request then
		// goes to $JS.API.CONSUMER.CREATE.<stream>.<name>.<filter>, the
		// only form Pulse's grants allow.
		FilterSubject:     StatePrefix + ">",
		DeliverPolicy:     jetstream.DeliverLastPerSubjectPolicy,
		AckPolicy:         jetstream.AckNonePolicy,
		InactiveThreshold: StatesConsumerIdle,
		MemoryStorage:     true,
		Replicas:          1,
	})
	if err != nil {
		return nil, err
	}
	pending := int(cons.CachedInfo().NumPending)
	var out []Change
	for got := 0; got < pending; {
		batch, err := cons.Fetch(min(pending-got, 256), jetstream.FetchMaxWait(10*time.Second))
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
			break
		}
		got += n
	}
	return out, nil
}

// StatesConsumerIdle is how long the states read's consumer outlives it
// before NATS removes it.
const StatesConsumerIdle = 30 * time.Second

// statesConsumer names a states read's consumer.
func statesConsumer() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "wisp-states-" + hex.EncodeToString(b[:])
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
