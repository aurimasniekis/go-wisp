package live_test

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/config"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/live"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/webchat"
)

var msgIn = regexp.MustCompile(`<msg id="(m\d+)" source="(\w+)"[^>]*>([^<]*)</msg>`)

// echo answers each message of an envelope where it came from; "ring me" is
// also answered with a call.
type echo struct{}

func (echo) Turn(_ context.Context, env string) (front.Answer, error) {
	var raw strings.Builder
	for _, m := range msgIn.FindAllStringSubmatch(env, -1) {
		fmt.Fprintf(&raw, `<reply to=%q re=%q>%s, yes.</reply>`, m[2], m[1], m[3])
		if m[3] == "ring me" {
			fmt.Fprintf(&raw, `<call via="telegram_call" re=%q>Ringing.</call>`, m[1])
		}
	}
	return front.Answer{Raw: raw.String(), SessionID: "s1", Model: "test"}, nil
}

func (echo) Close() error { return nil }

// setAccount gives the operator me another Telegram account.
func setAccount(t *testing.T, db *store.DB, account string) {
	t.Helper()
	d, err := setup.Load(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range d.Operators {
		if o.ID != "me" {
			continue
		}
		o.Telegram = account
		doc, err := json.Marshal(o)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := setup.NewStores(db).Config.Apply(t.Context(), "test", config.Write{Kind: setup.KindOperator, ID: o.ID, Doc: doc}); err != nil {
			t.Fatal(err)
		}
	}
}

func tell(t *testing.T, m *live.Manager, source, id, text string) {
	t.Helper()
	if _, err := m.Message(t.Context(), "me", front.Msg{ID: id, Source: source, Text: text}); err != nil {
		t.Fatal(err)
	}
}

func texts(msgs []webchat.Message) (out []string) {
	for _, m := range msgs {
		out = append(out, m.Text)
	}
	return out
}

// TestAccountAddedDuringACall: another operator's call puts off the rebuild;
// what is for an account that only the stored setup has goes to the web chat,
// a call's text too.
func TestAccountAddedDuringACall(t *testing.T) {
	db := startDB(t, "kim", "me")
	m, web, _ := telegramOff(t, db, idleBrain{}, echo{})
	if err := m.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond) // the warm-up
	if _, err := m.SetLive(t.Context(), "kim", "telegram_call", true); err != nil {
		t.Fatal(err)
	}
	setAccount(t, db, "@sam_example")
	m.Changed(t.Context())
	tell(t, m, "telegram_chat", "tg-1", "hello")
	tell(t, m, "telegram_chat", "tg-2", "ring me")
	want := []string{"hello, yes.", "ring me, yes.", "Ringing."}
	if got := texts(redirects(web)); !slices.Equal(got, want) {
		t.Errorf("web chat: %q, want %q", got, want)
	}
}

// TestAccountEditedDuringCall: the call that goes on is still answered, what
// is written goes to the web chat and not to the old account, and no new call
// is made.
func TestAccountEditedDuringCall(t *testing.T) {
	db := startDB(t, "me")
	w := runWisp(t, db, echo{}, nil)
	web := webchat.New("web")
	w.AddGateway(&live.Fallback{Of: "telegram", Calls: []string{"telegram_call"}, Web: web, Record: w.Emit,
		Account: func(string) (live.Gateway, bool) { return w.g, true }})
	if _, err := w.SetLive(t.Context(), "me", "telegram_call", true); err != nil {
		t.Fatal(err)
	}
	setAccount(t, db, "@somebody_else")
	w.Changed(t.Context())
	tell(t, w.Manager, "telegram_call", "tg-1", "one")
	tell(t, w.Manager, "telegram_call", "tg-2", "two")
	tell(t, w.Manager, "telegram_chat", "tg-3", "written")
	var got []string
	for _, d := range w.delivered() {
		got = append(got, d.Target+": "+d.Text)
	}
	if want := []string{"telegram_call: one, yes.", "telegram_call: two, yes."}; !slices.Equal(got, want) {
		t.Errorf("delivered %q, want %q", got, want)
	}
	if got, want := texts(redirects(web)), []string{"written, yes."}; !slices.Equal(got, want) {
		t.Errorf("web chat: %q, want %q", got, want)
	}
}

// TestReplacedAsAMessageArrives: a message that finds its assistant just
// before a setup change replaces it is answered by the new one, which takes
// its task; it waits for the new one while the old is being closed.
func TestReplacedAsAMessageArrives(t *testing.T) {
	db := startDB(t, "me")
	w := runWisp(t, db, reminder{}, nil)
	closing := make(chan struct{})
	var first sync.Once
	w.closing = func() {
		first.Do(func() {
			close(closing)
			time.Sleep(300 * time.Millisecond)
		})
	}
	var changed sync.WaitGroup
	var found sync.Once
	w.OnFound(func() {
		found.Do(func() {
			changed.Go(func() { w.Changed(context.Background()) })
			<-closing
		})
	})
	say(w, "tg-1")
	within(t, "the change", changed.Wait)
	if got := w.delivered(); len(got) != 1 {
		t.Errorf("delivered %+v, want 1", got)
	}
	w.stop(t)
	if n := tasks(t, db); n != 1 {
		t.Errorf("%d tasks, want 1", n)
	}
}

// TestUnreadableSetup: a stored operator that can't be read is no reason to
// lose a reply.
func TestUnreadableSetup(t *testing.T) {
	db := startDB(t, "me")
	w := runWisp(t, db, reminder{}, nil)
	if _, err := db.Write().ExecContext(t.Context(), `UPDATE resources SET doc = '{"telegram":5}' WHERE kind = ? AND id = 'me'`, setup.KindOperator); err != nil {
		t.Fatal(err)
	}
	say(w, "tg-1")
	if got := w.delivered(); len(got) != 1 {
		t.Errorf("delivered %+v, want 1", got)
	}
}
