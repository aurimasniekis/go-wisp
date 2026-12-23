package live_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/assistant"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/live"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

// held is a Front whose turns end only once it is let go.
type held struct {
	script
	release chan struct{}
}

func (h *held) Turn(ctx context.Context, env string) (front.Answer, error) {
	<-h.release
	return h.script.Turn(ctx, env)
}

func (s *script) given(text string) (n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, env := range s.seen {
		n += strings.Count(env, text)
	}
	return n
}

// A message that reaches an assistant which started late, while it looks for
// what the restart cut, is not taken for one of those.
func TestLateStartAnswersOnce(t *testing.T) {
	set, _ := fakeDocker(t)
	set(dockerDown)
	db := startDB(t, "me")
	at := time.Now().Add(-time.Minute)
	if err := trace.Insert(t.Context(), db, trace.Item{ID: trace.NewID(at), TS: at, Trace: "me", Type: "operator.message",
		Source: "telegram_chat", Data: map[string]any{"id": "tg-1", "text": "cut by the restart"}}); err != nil {
		t.Fatal(err)
	}
	items := trace.NewDBSink(db, nil)
	defer items.Close()
	c := newClock()
	sess := &held{release: make(chan struct{})}
	sess.answers = []string{
		`<reply to="telegram_chat" re="m1">First.</reply>`,
		`<reply to="telegram_chat" re="m2">Second.</reply>`,
		`<reply to="telegram_chat" re="m3">Again.</reply>`,
	}
	var m *live.Manager
	answered := make(chan struct{})
	m = live.New(live.Config{DB: db, Items: items, Lookup: apiKey, After: c.After, Now: c.Now,
		Start: func(ctx context.Context, d setup.Data, o assistant.Options) (*assistant.Assistant, error) {
			o.FrontAlone = false // a start that fails as a whole, as for realStart
			o.FrontStart = func(context.Context, string, string) (front.Session, error) { return sess, nil }
			return assistant.Start(ctx, d, o)
		},
		// Before what was cut is looked for.
		Started: func() {
			go func() {
				defer close(answered)
				if _, err := m.Message(context.Background(), "me", front.Msg{ID: "tg-2", Source: "telegram_chat", Text: "sent as it started"}); err != nil {
					t.Error(err)
				}
			}()
			waitFor(t, "the new message's item", func() bool {
				var n int
				err := db.Read().QueryRowContext(t.Context(), `SELECT count(*) FROM items WHERE type = 'operator.message' AND json_extract(data, '$.id') = 'tg-2'`).Scan(&n)
				return err == nil && n == 1
			})
		}})
	defer m.Close()
	g := &gateway{}
	m.AddGateway(g)
	if err := m.Start(t.Context()); err == nil {
		t.Fatal("started")
	}
	set(dockerUp)
	c.pass(c.next(t))
	waitFor(t, "the start", func() bool { return len(m.Operators()) == 1 })
	time.Sleep(200 * time.Millisecond) // the look for what was cut
	close(sess.release)
	<-answered
	waitFor(t, "both answers", func() bool { return sess.given("cut by the restart") > 0 && sess.given("sent as it started") > 0 })
	time.Sleep(200 * time.Millisecond)
	if cut, sent := sess.given("cut by the restart"), sess.given("sent as it started"); cut != 1 || sent != 1 {
		t.Errorf("the Front was given the cut message %d times, the new one %d times", cut, sent)
	}
}
