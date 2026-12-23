package iosapp_test

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/appfiles"
	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/attachment"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

const groupKey = "0123456789abcdef"

// upload puts a file of the app in the log and its store.
func (w *wisp) upload(t *testing.T, name string) string {
	t.Helper()
	release, err := w.files.Admit(t.Context(), "me", 1)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	f, err := w.files.Save(t.Context(), "me", appfiles.Upload{Meta: appfiles.Meta{Kind: appfiles.KindDocument, Name: name},
		Declared: "text/plain", Body: strings.NewReader("x")})
	if err != nil {
		t.Fatal(err)
	}
	return f.ID
}

// sendPart sends the row index of a group of size, with the caption on index 0.
func (w *wisp) sendPart(t *testing.T, index, size int) applog.Accepted {
	t.Helper()
	s := applog.Send{ClientID: int64(100 + index), Chat: applog.QuickChat, Written: time.Now(),
		File: w.upload(t, fmt.Sprintf("p%d.txt", index)), Group: applog.Group{Key: groupKey, Index: index, Size: size}}
	if index == 0 {
		s.Text, s.Format = "Three from the garden", "plain"
	}
	a, _, err := w.app.Accept(t.Context(), "me", s)
	if err != nil {
		t.Fatal(err)
	}
	w.gw.Wake("me")
	return a
}

// inOrder says whether s has the parts one after the other.
func inOrder(s string, parts ...string) bool {
	for _, p := range parts {
		i := strings.Index(s, p)
		if i < 0 {
			return false
		}
		s = s[i+len(p):]
	}
	return true
}

func answerAll(id, _ string) string {
	return fmt.Sprintf(`<reply to="ios_client" re=%q>Lovely.</reply>`, id)
}

// states are the states of the operator's rows, by id.
func (w *wisp) states(t *testing.T) (out []string) {
	t.Helper()
	for _, r := range w.rows(t) {
		if r.From == applog.FromOperator {
			out = append(out, fmt.Sprintf("%d %s", r.ID, r.State))
		}
	}
	return out
}

// replied are the rows the assistant's rows answer.
func (w *wisp) replied(t *testing.T) (out []int64) {
	t.Helper()
	for _, r := range w.rows(t) {
		if r.From != applog.FromOperator {
			out = append(out, r.ReplyTo)
		}
	}
	return out
}

// A group is one turn, in whatever order its rows arrive, and begins once it is
// complete.
func TestGroupInEveryOrder(t *testing.T) {
	t.Parallel()
	for _, order := range [][]int{{0, 1, 2}, {0, 2, 1}, {1, 0, 2}, {1, 2, 0}, {2, 0, 1}, {2, 1, 0}} {
		t.Run(fmt.Sprint(order), func(t *testing.T) {
			t.Parallel()
			m := &model{say: answerAll}
			w := run(t, seeded(t), m, options{idle: time.Minute, most: time.Minute})
			for _, i := range order {
				w.sendPart(t, i, 3)
			}
			w.settled(t)
			if n := m.turns.Load(); n != 1 {
				t.Errorf("%d turns", n)
			}
			if !inOrder(m.sent(), "Three from the garden", "p0.txt", "p1.txt", "p2.txt") {
				t.Errorf("the Front got %q", m.sent())
			}
			if got := w.states(t); !slices.Equal(got, []string{"1 done", "2 done", "3 done"}) {
				t.Errorf("states %q", got)
			}
			if got := w.replied(t); !slices.Equal(got, []int64{1}) {
				t.Errorf("replies to %v", got)
			}
		})
	}
}

// A group whose last row doesn't come is answered with what is there, and the
// row that comes afterwards is a message of its own under its reserved id.
func TestGroupLateRow(t *testing.T) {
	t.Parallel()
	m := &model{say: answerAll}
	// The rows are stored some minutes ago and the gateway starts afterwards, so
	// that the wait is over for sure; the late row still gets its id.
	var behind atomic.Int64
	behind.Store(int64(5 * time.Minute))
	w := run(t, seeded(t), m, options{idle: 4 * time.Minute, most: 4 * time.Minute, held: true,
		now: func() time.Time { return time.Now().Add(-time.Duration(behind.Load())) }})
	w.sendPart(t, 2, 3)
	w.sendPart(t, 0, 3)
	w.send(t, 7, "and a text", 0)
	behind.Store(0)
	if err := w.gw.Start(t.Context(), w.lm); err != nil {
		t.Fatal(err)
	}
	w.settled(t)
	if n := m.turns.Load(); n != 2 || strings.Contains(m.sent(), "p1.txt") {
		t.Fatalf("%d turns: %q", n, m.sent())
	}
	if late := w.sendPart(t, 1, 3); late.ID != 2 {
		t.Fatalf("the late row's id: %d", late.ID)
	}
	w.settled(t)
	if n := m.turns.Load(); n != 3 || !strings.Contains(m.sent(), "p1.txt") {
		t.Fatalf("%d turns: %q", n, m.sent())
	}
	if got := w.replied(t); !slices.Equal(got, []int64{1, 4, 2}) {
		t.Errorf("replies to %v", got)
	}
}

// A stop while a group waits, and one that cuts its turn: it is one message
// afterwards all the same, answered once.
func TestGroupStopped(t *testing.T) {
	t.Parallel()
	for _, inTurn := range []bool{false, true} {
		t.Run(fmt.Sprintf("in the turn %v", inTurn), func(t *testing.T) {
			t.Parallel()
			db := seeded(t)
			began := make(chan struct{}, 1)
			m := &model{say: answerAll, before: func(ctx context.Context) error {
				began <- struct{}{}
				<-ctx.Done()
				return ctx.Err()
			}}
			o := options{idle: time.Minute, most: time.Minute}
			if inTurn {
				// Both rows are there before the gateway starts, so that the
				// group's short wait can't end between them.
				o = options{idle: 50 * time.Millisecond, most: time.Second, held: true}
			}
			w := run(t, db, m, o)
			w.sendPart(t, 1, 3)
			w.sendPart(t, 0, 3)
			if inTurn {
				if err := w.gw.Start(t.Context(), w.lm); err != nil {
					t.Fatal(err)
				}
				<-began
			} else {
				time.Sleep(100 * time.Millisecond)
				if m.turns.Load() != 0 {
					t.Fatal("it did not wait")
				}
			}
			w.stop(t)

			m = &model{say: answerAll}
			w = run(t, db, m, options{idle: 50 * time.Millisecond, most: time.Second})
			w.settled(t)
			if n := m.turns.Load(); n != 1 || !inOrder(m.sent(), "p0.txt", "p1.txt") {
				t.Errorf("%d turns: %q", n, m.sent())
			}
			if got := w.replied(t); !slices.Equal(got, []int64{1}) {
				t.Errorf("replies to %v", got)
			}
			if got := w.states(t); !slices.Equal(got, []string{"1 done", "2 done"}) {
				t.Errorf("states %q", got)
			}
		})
	}
}

// TestGroupAnsweredWithShortKeep: a group had its turn and wisp was killed
// before its rows were marked. The next start finds the answer, also when
// conversations.keep is over since, so the row that comes afterwards is a
// message of its own and isn't taken for an answered one.
func TestGroupAnsweredWithShortKeep(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	d, err := setup.Load(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	d.Conversations.Keep = time.Hour
	if err := setup.Save(t.Context(), setup.NewStores(db), d, "test"); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(filepath.Dir(db.Path()), "killed.db") // with the files
	var once sync.Once
	w := run(t, db, &model{say: answerAll}, options{idle: 50 * time.Millisecond, most: time.Second, held: true, at: func(step string) {
		if step == "answer written" {
			once.Do(func() {
				if err := db.Snapshot(context.Background(), path); err != nil {
					t.Error(err)
				}
			})
		}
	}})
	w.sendPart(t, 0, 3)
	w.sendPart(t, 1, 3)
	if err := w.gw.Start(t.Context(), w.lm); err != nil {
		t.Fatal(err)
	}
	w.settled(t)
	w.stop(t)

	db = openDB(t, path)
	change(t, db, "UPDATE app_messages SET state = 'queued'")
	// Ids begin with their time, in ten characters.
	change(t, db, "UPDATE items SET id = ? || substr(id, 11)", trace.NewID(time.Now().Add(-2 * time.Hour))[:10])
	m := &model{say: answerAll}
	w = run(t, db, m, options{idle: 50 * time.Millisecond, most: time.Second, held: true})
	w.sendPart(t, 2, 3)
	if err := w.gw.Start(t.Context(), w.lm); err != nil {
		t.Fatal(err)
	}
	w.settled(t)
	if n := m.turns.Load(); n != 1 || !strings.Contains(m.sent(), "p2.txt") || strings.Contains(m.sent(), "p1.txt") {
		t.Errorf("%d turns: %q", n, m.sent())
	}
	if got := w.replied(t); !slices.Equal(got, []int64{1, 3}) {
		t.Errorf("replies to %v", got)
	}
}

func picture(t *testing.T, width int) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewGray(image.Rect(0, 0, width, 2))); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// made is a file the assistant made.
func (w *wisp) made(t *testing.T, name string, b []byte) attachment.Attachment {
	t.Helper()
	a, err := w.store.Upload(attachment.Attachment{Operator: "me", Name: name, Source: "worker"}, bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func (w *wisp) deliver(t *testing.T, turn string, d front.Delivery) {
	t.Helper()
	if err := w.gw.Deliver(t.Context(), persona.Operator{ID: "me"}, d, turn); err != nil {
		t.Fatal(err)
	}
}

// An assistant's files are rows of one group after its text, each with its
// record, however often the delivery comes.
func TestDeliveryWithFiles(t *testing.T) {
	t.Parallel()
	w := run(t, seeded(t), &model{say: answerAll}, options{held: true})
	sent := w.upload(t, "mine.txt")
	mine, err := w.store.Get("me", sent)
	if err != nil {
		t.Fatal(err)
	}
	photo, wide := w.made(t, "a.png", picture(t, 30)), w.made(t, "b.png", picture(t, 5000))
	pruned := w.made(t, "c.txt", []byte("gone"))
	if err := w.store.Remove("me", pruned.ID); err != nil {
		t.Fatal(err)
	}
	long := strings.Repeat("word ", 4000)
	d := front.Delivery{Kind: front.KindSend, Target: front.SourceApp, Re: "n1", N: 1, Text: long,
		Files: []attachment.Attachment{photo, wide, mine, pruned}}
	w.deliver(t, "turn1", d)
	w.deliver(t, "turn1", d)
	w.deliver(t, "turn2", front.Delivery{Kind: front.KindSend, Target: front.SourceApp, Re: "n2", N: 1,
		Files: []attachment.Attachment{photo}})

	rows := w.rows(t)
	if len(rows) != 6 {
		t.Fatalf("%d rows", len(rows))
	}
	if rows[0].File != "" || rows[0].Group.Key != "" || rows[0].Text == "" {
		t.Errorf("the first part: %+v", rows[0])
	}
	if rows[1].Text == "" || rows[2].Text != "" {
		t.Errorf("the caption: %q %q", rows[1].Text, rows[2].Text)
	}
	for i, want := range []struct {
		id, kind string
		width    int
		gone     bool
	}{{photo.ID, "photo", 30, false}, {wide.ID, "document", 5000, false}, {sent, "document", 0, false}, {pruned.ID, "document", 0, true}} {
		r := rows[i+1]
		f := r.Attachment
		if f == nil || f.ID != want.id || f.Kind != want.kind || f.Width != want.width || f.Gone() != want.gone {
			t.Errorf("row %d: %+v", r.ID, f)
		}
		if r.ID != rows[0].ID+int64(i)+1 || r.Group != (applog.Group{Key: rows[1].Group.Key, Index: i, Size: 4}) || r.Group.Key == "" {
			t.Errorf("row %d: group %+v", r.ID, r.Group)
		}
	}
	if last := rows[5]; last.File != photo.ID || last.Text != "" || last.Group.Key != "" {
		t.Errorf("sent again: %+v", last)
	}
}

// A kill after an answer's items were written and before its rows: the next
// start stores it with its files, once.
func TestFilesAfterARestart(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	m := &model{say: answerAll}
	w := run(t, db, m, options{held: true})
	sent := w.send(t, 7, "the chart", 0)
	a := w.made(t, "chart.png", picture(t, 30))
	at := time.Now()
	w.items.Emit(trace.Item{ID: trace.NewID(at), TS: at, Trace: "me", Span: "turn1", Type: "front.block",
		Actor: trace.Actor{Kind: trace.ActorRuntime, ID: "test"},
		Data: map[string]any{"kind": "send", "target": front.SourceApp, "re": "app-7", "text": "Here.", "n": 1,
			"files": []map[string]any{{"id": a.ID, "kind": a.Kind, "name": a.Name, "mime": a.MIME, "size": a.Size}}}})
	w.stop(t)

	for range 2 {
		m := &model{say: answerAll}
		w = run(t, db, m, options{})
		w.settled(t)
		rows := w.rows(t)
		if len(rows) != 2 || rows[1].File != a.ID || rows[1].Text != "Here." || rows[1].ReplyTo != sent.ID || m.turns.Load() != 0 {
			t.Fatalf("rows %+v", rows)
		}
		w.stop(t)
	}
}

// A reply to a file without a caption tells the Front which file it is.
func TestReplyToAFile(t *testing.T) {
	t.Parallel()
	m := &model{say: answerAll}
	w := run(t, seeded(t), m, options{})
	w.deliver(t, "turn1", front.Delivery{Kind: front.KindSend, Target: front.SourceApp, Re: "n1", N: 1,
		Files: []attachment.Attachment{w.made(t, "chart.png", picture(t, 30))}})
	rows := w.rows(t)
	if len(rows) != 1 || rows[0].Text != "" {
		t.Fatalf("rows %+v", rows)
	}
	w.send(t, 7, "what is on it?", rows[0].ID)
	w.settled(t)
	if !strings.Contains(m.sent(), "chart.png") {
		t.Errorf("the Front got %q", m.sent())
	}
}

// A delivery whose time ended before its files were read is stored later, with
// one row and one record per file.
func TestDeliveryCut(t *testing.T) {
	t.Parallel()
	w := run(t, seeded(t), &model{say: answerAll}, options{})
	d := front.Delivery{Kind: front.KindSend, Target: front.SourceApp, Re: "n1", N: 1,
		Files: []attachment.Attachment{w.made(t, "a.txt", []byte("a")), w.made(t, "b.txt", []byte("b"))}}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for range 2 {
		if err := w.gw.Deliver(ctx, persona.Operator{ID: "me"}, d, "turn1"); err != nil {
			t.Fatal(err)
		}
	}
	// What is stored behind them is stored after them.
	w.deliver(t, "turn2", front.Delivery{Kind: front.KindSend, Target: front.SourceApp, Re: "n2", N: 1, Text: "after"})
	for start := time.Now(); len(w.rows(t)) < 3; time.Sleep(10 * time.Millisecond) {
		if time.Since(start) > 10*time.Second {
			t.Fatalf("rows %+v", w.rows(t))
		}
	}
	rows := w.rows(t)
	if len(rows) != 3 || rows[0].Attachment == nil || rows[0].Attachment.ID != d.Files[0].ID ||
		rows[1].Attachment == nil || rows[1].Attachment.ID != d.Files[1].ID || rows[2].Text != "after" {
		t.Errorf("rows %+v", rows)
	}
}

// While the store can't be marked, an answer's files go as lines of its text,
// and no record is stored.
func TestDeliveryFilesUnmarked(t *testing.T) {
	t.Parallel()
	w := run(t, seeded(t), &model{say: answerAll}, options{held: true})
	a := w.made(t, "c.txt", []byte("made"))
	// A link into a folder that isn't there: no marker can be made.
	if err := os.Symlink(filepath.Join(t.TempDir(), "no", "file"), w.files.Marker()); err != nil {
		t.Fatal(err)
	}
	w.deliver(t, "turn-1", front.Delivery{Kind: front.KindSend, Target: front.SourceApp, Re: "n-1", Text: "Here it is.", N: 1,
		Files: []attachment.Attachment{a}})
	rows := w.rows(t)
	if len(rows) != 1 || rows[0].File != "" || rows[0].Text != "Here it is.\n\n"+a.Line() {
		t.Errorf("rows: %+v", rows)
	}
	if has, err := w.app.HasFiles(t.Context()); err != nil || has {
		t.Errorf("a file record: %v %v", has, err)
	}
}
