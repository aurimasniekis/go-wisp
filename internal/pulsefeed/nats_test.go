package pulsefeed

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-pulse/pkg/pulse"
	"github.com/aurimasniekis/go-pulse/pkg/pulse/envelope"
	"github.com/aurimasniekis/go-pulse/pkg/pulse/statesig"
	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// TestNATSSource runs the source against a real JetStream server: the states
// read takes each state's latest verified change, and Follow delivers new
// events, state changes with their payload, and drops unsigned ones.
func TestNATSSource(t *testing.T) {
	ctx := t.Context()
	srv, err := server.NewServer(&server.Options{Host: "127.0.0.1", Port: -1, JetStream: true, StoreDir: t.TempDir(), NoSigs: true})
	if err != nil {
		t.Fatal(err)
	}
	go srv.Start()
	defer srv.Shutdown()
	if !srv.ReadyForConnections(10 * time.Second) {
		t.Fatal("nats did not start")
	}
	nc, err := nats.Connect(srv.ClientURL())
	if err != nil {
		t.Fatal(err)
	}
	defer nc.Close()
	js, err := jetstream.New(nc)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: pulse.DefaultStream, Subjects: []string{"evt.>"}}); err != nil {
		t.Fatal(err)
	}
	signer, err := statesig.GenerateSigner()
	if err != nil {
		t.Fatal(err)
	}
	publish := func(subject string, data any, sign bool) {
		t.Helper()
		b, _ := json.Marshal(data)
		m, err := envelope.Encode(envelope.Event{Subject: subject, Type: "test.v1", Data: b, ContentType: "application/json"})
		if err != nil {
			t.Fatal(err)
		}
		if sign {
			m.Header.Set("Nats-Msg-Id", fmt.Sprintf("%s-%d", subject, time.Now().UnixNano()))
			signer.SignMsg(m)
		}
		if _, err := js.PublishMsg(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	state := func(name string, rev uint64, v any) map[string]any {
		return map[string]any{"name": name, "active": true, "value": v, "revision": rev, "changed_at": time.Now().UTC()}
	}
	publish(StatePrefix+"car.driving", state("car.driving", 1, false), true)
	publish(StatePrefix+"car.driving", state("car.driving", 2, true), true)
	publish(StatePrefix+"me.location", state("me.location", 1, map[string]any{"place": "home"}), true)
	publish(StatePrefix+"fake.state", state("fake.state", 1, "forged"), false)
	publish("evt.home.door.opened", map[string]any{"door": "front"}, false)

	c, err := pulse.New(nc, "test")
	if err != nil {
		t.Fatal(err)
	}
	src := &natsSource{c: c, keys: func(context.Context) ([]pulse.StateKey, error) { return []pulse.StateKey{signer.Key()}, nil }, log: nil}
	src.log = discard()
	got, err := src.States(ctx)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]Change{}
	for _, ch := range got {
		byName[ch.Name] = ch
	}
	if len(got) != 2 || byName["car.driving"].Revision != 2 || string(byName["car.driving"].Value) != "true" || byName["me.location"].Revision != 1 {
		t.Fatalf("states %+v", got)
	}

	fctx, cancel := context.WithCancel(ctx)
	defer cancel()
	events := make(chan Event, 10)
	go func() { _ = src.Follow(fctx, "evt.>", func(e Event) { events <- e }) }()
	time.Sleep(300 * time.Millisecond) // the subscription is up: OnlyNew
	publish(StatePrefix+"fake.state", state("fake.state", 2, "forged"), false)
	publish(StatePrefix+"car.driving", state("car.driving", 3, false), true)
	publish("evt.home.door.closed", map[string]any{"door": "front"}, false)
	var seen []string
	timeout := time.After(10 * time.Second)
	for len(seen) < 2 {
		select {
		case e := <-events:
			seen = append(seen, e.Subject)
			if e.Subject == StatePrefix+"car.driving" && (e.Change == nil || e.Change.Revision != 3) {
				t.Errorf("state change without its payload: %+v", e)
			}
		case <-timeout:
			t.Fatalf("events: %v", seen)
		}
	}
	if fmt.Sprint(seen) != "[evt.pulse.state.changed.car.driving evt.home.door.closed]" {
		t.Errorf("followed %v; the unsigned state change must be dropped", seen)
	}

	// wisp publishes its own events: stored in the stream as Pulse events.
	if err := src.Publish(ctx, "evt.wisp.session.started", "wisp.session.started.v1", map[string]any{"origin": "front"}); err != nil {
		t.Fatal(err)
	}
	stream, err := js.Stream(ctx, pulse.DefaultStream)
	if err != nil {
		t.Fatal(err)
	}
	msg, err := stream.GetLastMsgForSubject(ctx, "evt.wisp.session.started")
	if err != nil {
		t.Fatal(err)
	}
	ev := envelope.Decode(msg.Subject, msg.Header, msg.Data)
	if ev.Type != "wisp.session.started.v1" || !strings.Contains(string(ev.Data), `"origin":"front"`) {
		t.Errorf("published %+v", ev)
	}
}

func discard() *slog.Logger { return slog.New(slog.DiscardHandler) }

// TestStatesNeverDeletes: credentials that may not delete consumers (as
// Pulse's are) read the states with no permission violation, and the
// consumer is left to expire.
func TestStatesNeverDeletes(t *testing.T) {
	ctx := t.Context()
	srv, err := server.NewServer(&server.Options{Host: "127.0.0.1", Port: -1, JetStream: true, StoreDir: t.TempDir(), NoSigs: true,
		Users: []*server.User{
			{Username: "admin", Password: "a"},
			{Username: "wisp", Password: "w", Permissions: &server.Permissions{Publish: &server.SubjectPermission{
				// As Pulse grants: consumers are created only with their filter
				// in the subject, and never deleted.
				Allow: []string{">"}, Deny: []string{"$JS.API.CONSUMER.DELETE.>", "$JS.API.CONSUMER.CREATE.*.*"}}}},
		}})
	if err != nil {
		t.Fatal(err)
	}
	go srv.Start()
	defer srv.Shutdown()
	if !srv.ReadyForConnections(10 * time.Second) {
		t.Fatal("nats did not start")
	}
	admin, err := nats.Connect(srv.ClientURL(), nats.UserInfo("admin", "a"))
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	js, err := jetstream.New(admin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: pulse.DefaultStream, Subjects: []string{"evt.>"}}); err != nil {
		t.Fatal(err)
	}
	signer, err := statesig.GenerateSigner()
	if err != nil {
		t.Fatal(err)
	}
	// More states than one fetch takes.
	const states = 300
	for i := range states {
		name := fmt.Sprintf("s.n%d", i)
		b, _ := json.Marshal(map[string]any{"name": name, "active": true, "value": i, "revision": 1, "changed_at": time.Now().UTC()})
		m, err := envelope.Encode(envelope.Event{Subject: StatePrefix + name, Type: "test.v1", Data: b, ContentType: "application/json"})
		if err != nil {
			t.Fatal(err)
		}
		m.Header.Set("Nats-Msg-Id", name)
		signer.SignMsg(m)
		if _, err := js.PublishMsg(ctx, m); err != nil {
			t.Fatal(err)
		}
	}

	var mu sync.Mutex
	var async []error
	nc, err := nats.Connect(srv.ClientURL(), nats.UserInfo("wisp", "w"), nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
		mu.Lock()
		async = append(async, err)
		mu.Unlock()
	}))
	if err != nil {
		t.Fatal(err)
	}
	defer nc.Close()
	c, err := pulse.New(nc, "test")
	if err != nil {
		t.Fatal(err)
	}
	src := &natsSource{c: c, keys: func(context.Context) ([]pulse.StateKey, error) { return []pulse.StateKey{signer.Key()}, nil }, log: discard()}
	for range 2 {
		got, err := src.States(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != states {
			t.Fatalf("%d states, want %d", len(got), states)
		}
	}
	time.Sleep(200 * time.Millisecond) // async errors arrive after the call
	mu.Lock()
	defer mu.Unlock()
	if len(async) > 0 {
		t.Fatalf("async errors: %v", async)
	}
	info, err := js.Stream(ctx, pulse.DefaultStream)
	if err != nil {
		t.Fatal(err)
	}
	if si, _ := info.Info(ctx); si.State.Consumers != 2 {
		t.Errorf("%d consumers, want one per read, left to expire", si.State.Consumers)
	}
}
