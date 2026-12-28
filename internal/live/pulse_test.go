package live_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-pulse/pkg/pulse"
	"github.com/aurimasniekis/go-pulse/pkg/pulse/envelope"
	"github.com/aurimasniekis/go-pulse/pkg/pulse/statesig"
	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nkeys"

	"github.com/aurimasniekis/go-wisp/internal/assistant"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/live"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/store/storetest"
	"github.com/aurimasniekis/go-wisp/migrations"
)

// testCreds is a .creds for a Pulse client (a user JWT tagged with its
// client id, and its seed).
func testCreds(t *testing.T) string {
	t.Helper()
	akp, _ := nkeys.CreateAccount()
	ukp, _ := nkeys.CreateUser()
	upub, _ := ukp.PublicKey()
	uc := jwt.NewUserClaims(upub)
	uc.Tags.Add("pulse-client:wisp-test")
	tok, err := uc.Encode(akp)
	if err != nil {
		t.Fatal(err)
	}
	seed, _ := ukp.Seed()
	creds, err := jwt.FormatUserConfig(tok, seed)
	if err != nil {
		t.Fatal(err)
	}
	return string(creds)
}

// TestPulseFeed: an operator with a pulse section follows Pulse over NATS
// with the creds from its secret, starts from the states' latest verified
// changes, follows new events, and the console sees what it read.
func TestPulseFeed(t *testing.T) {
	ctx := t.Context()
	ns, err := server.NewServer(&server.Options{Host: "127.0.0.1", Port: -1, JetStream: true, StoreDir: t.TempDir(), NoSigs: true})
	if err != nil {
		t.Fatal(err)
	}
	go ns.Start()
	defer ns.Shutdown()
	if !ns.ReadyForConnections(10 * time.Second) {
		t.Fatal("nats did not start")
	}
	nc, err := nats.Connect(ns.ClientURL())
	if err != nil {
		t.Fatal(err)
	}
	defer nc.Close()
	js, _ := jetstream.New(nc)
	if _, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: pulse.DefaultStream, Subjects: []string{"evt.>"}}); err != nil {
		t.Fatal(err)
	}
	signer, _ := statesig.GenerateSigner()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/state-keys" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []any{map[string]any{"public_key": signer.Key().String()}}})
	}))
	defer api.Close()
	n := 0
	publish := func(subject string, data any, sign bool) {
		t.Helper()
		n++
		b, _ := json.Marshal(data)
		m, _ := envelope.Encode(envelope.Event{Subject: subject, Type: "test.v1", Data: b, ContentType: "application/json"})
		if sign {
			m.Header.Set("Nats-Msg-Id", fmt.Sprintf("m-%d", n))
			signer.SignMsg(m)
		}
		if _, err := js.PublishMsg(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	publish("evt.pulse.state.changed.car.driving", map[string]any{"name": "car.driving", "active": true, "value": true, "revision": 4}, true)

	db, err := store.Open(ctx, store.Options{Path: storetest.Path(t), Migrations: migrations.Main(), Extra: migrations.Go()})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	d := setup.Default()
	d.Operators = []persona.Operator{{ID: "me", Name: "Sam Example",
		Pulse: &persona.PulseFeed{URL: ns.ClientURL(), Creds: "${PULSE_CREDS}", API: api.URL, Subject: "evt.>", Publish: true}}}
	for i, f := range d.Catalog.Status {
		if f.Name == "activity" {
			d.Catalog.Status[i].Expr = `states["car.driving"] == true || state("phone.driving")?.active == true ? "driving" : nil`
		}
	}
	if _, err := setup.Seed(ctx, setup.NewStores(db), d, "test"); err != nil {
		t.Fatal(err)
	}
	creds := testCreds(t)
	lookup := func(name string) string {
		if name == "PULSE_CREDS" {
			return creds
		}
		return ""
	}
	// Everything wisp publishes, from the start.
	sub, err := nc.SubscribeSync("evt.wisp.>")
	if err != nil {
		t.Fatal(err)
	}
	var a *assistant.Assistant
	check := func(string) error { return nil }
	m := live.New(live.Config{DB: db, Lookup: lookup, SecretCheck: check, Start: func(ctx context.Context, d setup.Data, o assistant.Options) (*assistant.Assistant, error) {
		if o.SecretCheck == nil {
			t.Error("the assistant got no secret check")
		}
		o.Brain = false // no container here; the feed still feeds the status
		o.FrontStart = func(context.Context, string, string) (front.Session, error) { return &script{}, nil }
		var err error
		a, err = assistant.Start(ctx, d, o)
		return a, err
	}})
	defer m.Close()
	if err := m.Start(ctx); err != nil {
		t.Fatal(err)
	}
	wait := func(what string, ok func(live.Brain) bool) live.Brain {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if bs := m.Brains(); len(bs) == 1 && bs[0].Pulse != nil && ok(bs[0]) {
				return bs[0]
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("%s: %+v", what, m.Brains())
		return live.Brain{}
	}
	wait("connected", func(b live.Brain) bool { return b.Pulse.Connected && !b.Pulse.LastRead.IsZero() })
	// The console sees the states, and the status they give.
	if w := m.Brains()[0].World; len(w.States) == 0 || w.States[0].Name != "car.driving" || w.Computed["activity"] != "driving" ||
		!slices.Contains(w.Fields, "activity") {
		t.Errorf("world: %+v", w)
	}
	if _, computed := a.Status(); computed["activity"] != "driving" {
		got := computed["activity"]
		t.Errorf("activity = %q, want driving from the starting state", got)
	}
	publish("evt.home.door.opened", map[string]any{"door": "back"}, false)
	publish("evt.pulse.state.changed.car.driving", map[string]any{"name": "car.driving", "active": true, "value": false, "revision": 5}, true)
	b := wait("two events", func(b live.Brain) bool { return b.Pulse.Events == 2 })
	if b.Pulse.States != 1 || b.Pulse.Error != "" || b.Pulse.Subject != "evt.>" {
		t.Errorf("status %+v", b.Pulse)
	}
	if _, computed := a.Status(); computed["activity"] == "driving" {
		got := computed["activity"]
		t.Errorf("activity still %q after car.driving went false", got)
	}
	// Active is Pulse's: a state that ended keeps a value, and is not active.
	publish("evt.pulse.state.changed.phone.driving", map[string]any{"name": "phone.driving", "active": false, "value": map[string]any{"driving": false}, "revision": 1}, true)
	wait("ended state", func(b live.Brain) bool { return b.Pulse.Events == 3 })
	if _, computed := a.Status(); computed["activity"] == "driving" {
		t.Error("an ended state with a value counted as active")
	}
	publish("evt.pulse.state.changed.phone.driving", map[string]any{"name": "phone.driving", "active": true, "value": map[string]any{"driving": true}, "revision": 2}, true)
	wait("active state", func(b live.Brain) bool { return b.Pulse.Events == 4 })
	if _, computed := a.Status(); computed["activity"] != "driving" {
		got := computed["activity"]
		t.Errorf("activity = %q with phone.driving active, want driving", got)
	}

	// What happens on wisp goes to Pulse: a message from the operator
	// starts a conversation; neither carries the message's text.
	_, _ = m.Message(ctx, "me", front.Msg{ID: "tg-9", Source: "telegram_chat", Text: "the secret words"})
	got := map[string]bool{}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && (!got["evt.wisp.message.received"] || !got["evt.wisp.conversation.started"]) {
		msg, err := sub.NextMsg(time.Second)
		if err != nil {
			continue
		}
		got[msg.Subject] = true
		if strings.Contains(string(msg.Data), "secret") {
			t.Errorf("%s carries the text: %s", msg.Subject, msg.Data)
		}
	}
	if !got["evt.wisp.message.received"] || !got["evt.wisp.conversation.started"] {
		t.Errorf("published %v", got)
	}
	wait("published", func(b live.Brain) bool { return b.Pulse.Publishing && b.Pulse.Published >= 2 })
	if b := m.Brains()[0]; b.Pulse.Events != 4 {
		t.Errorf("wisp's own events reached the assistant: %d events", b.Pulse.Events)
	}
}
