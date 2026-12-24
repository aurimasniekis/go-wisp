package api_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/aurimasniekis/go-x/auth/rbac"
	"github.com/aurimasniekis/go-x/herdr/core"
	"github.com/aurimasniekis/go-x/herdr/core/coretest"
	"github.com/aurimasniekis/go-x/term/recording"

	"github.com/aurimasniekis/go-wisp/internal/api"
	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/worker"
)

type termRig struct {
	c    *client
	l    *applog.Log
	deps *api.Deps
	m    *worker.Manager
	fake *coretest.Core
}

// terminalRig is a server with workers, whose operator "me" has the thread t-1
// in the app's log.
func terminalRig(t *testing.T, ping time.Duration, mod func(*worker.Config)) termRig {
	t.Helper()
	fake := coretest.New(t)
	dir := t.TempDir()
	cfg := worker.Config{Dir: dir, Hook: []string{"/bin/wisp"}, Core: fake.Client(t.Context()), StopGrace: 10 * time.Millisecond}
	if mod != nil {
		mod(&cfg)
	}
	m, err := worker.Open(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	r := termRig{m: m, fake: fake}
	r.c = newServerWith(t, func(d *api.Deps) {
		d.Workers, r.deps = m, d
		api.SetAppStreamTimes(d, 0, ping, 0)
	})
	r.l = r.deps.AppLog
	if err := r.l.Write(t.Context(), "me", func(tx *applog.Tx) error {
		_, err := tx.AddThread("t-1", "")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return r
}

// start starts a worker with its row, and waits until it records.
func (r termRig) start(t *testing.T) string {
	t.Helper()
	in, err := r.m.Start(t.Context(), worker.Spec{Operator: "me", Thread: "t-1", Goal: "plant"})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.l.Write(t.Context(), "me", func(tx *applog.Tx) error {
		_, err := tx.InsertInner(applog.Row{Kind: applog.KindWorker, Chat: applog.QuickChat, From: applog.FromBrain, Ref: in.ID, Job: "t-1"},
			applog.Inner{Worker: &applog.InnerWorker{ID: in.ID, State: applog.WorkerRunning}})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	opened(t, r.m, in.ID)
	return in.ID
}

func (r termRig) finish(t *testing.T, id string) {
	t.Helper()
	zero := 0
	r.fake.Finish(id, core.TerminalEnd{Reason: core.ReasonExited, ExitCode: &zero})
	waitUntil(t, "the recording's end", func() bool { return !r.m.Recording(id) })
}

func waitUntil(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("waiting for " + what)
		}
	}
}

// rewrite replaces a finished worker's recording with these records.
func (r termRig) rewrite(t *testing.T, id string, records ...recording.Record) {
	t.Helper()
	dir := r.m.RecordingDir(id)
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	w, err := recording.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, rec := range records {
		if _, err := w.Append(rec); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
}

func out(seq uint64, data string) recording.Record {
	return recording.Record{Seq: seq, Kind: recording.KindOutput, Data: []byte(data)}
}

func sized(seq uint64, kind recording.Kind, cols, rows int) recording.Record {
	return recording.Record{Seq: seq, Kind: kind, Cols: cols, Rows: rows}
}

type termData struct {
	Position int64  `json:"position"`
	Reset    bool   `json:"reset"`
	Cols     int    `json:"cols"`
	Rows     int    `json:"rows"`
	Prelude  string `json:"prelude"`
	Live     bool   `json:"live"`
	Data     string `json:"data"`
	Reason   string `json:"reason"`
}

func (s *stream) term() (string, termData) {
	s.t.Helper()
	f := s.next()
	var d termData
	if err := json.Unmarshal([]byte(f.data), &d); err != nil {
		s.t.Fatalf("%+v: %v", f, err)
	}
	if f.event == "output" && f.id != fmt.Sprint(d.Position) {
		s.t.Errorf("id %q of position %d", f.id, d.Position)
	}
	return f.event, d
}

// all reads a stream to its end: the events in short, and the output's bytes.
func (s *stream) all() (story []string, output []byte) {
	s.t.Helper()
	for {
		event, d := s.term()
		switch event {
		case "start":
			story = append(story, fmt.Sprintf("start %d %t %dx%d", d.Position, d.Reset, d.Cols, d.Rows))
		case "output":
			b, err := base64.StdEncoding.DecodeString(d.Data)
			if err != nil || len(b) > 64<<10 {
				s.t.Fatalf("output of %d bytes, %v", len(b), err)
			}
			output = append(output, b...)
			story = append(story, fmt.Sprintf("output %d %s", d.Position, short(b)))
		case "size":
			story = append(story, fmt.Sprintf("size %dx%d", d.Cols, d.Rows))
		case "gap":
			story = append(story, "gap")
		case "end":
			return append(story, "end "+d.Reason), output
		}
	}
}

func short(b []byte) string {
	if len(b) > 20 {
		return fmt.Sprintf("(%d)", len(b))
	}
	return string(b)
}

func (r termRig) open(id, query string, header ...string) *stream {
	return r.c.events("/app/me/workers/"+id+"/terminal"+query, header...)
}

func same(t *testing.T, got []string, want ...string) {
	t.Helper()
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// A live worker's terminal: what it showed, what it shows and its end; a late
// viewer gets the same bytes.
func TestAppTerminalLive(t *testing.T) {
	t.Parallel()
	r := terminalRig(t, 0, nil)
	id := r.start(t)
	r.fake.Output(id, []byte("first\r\n"))
	stored(t, r.m, id, "first")

	s := r.open(id, "")
	if s.res.StatusCode != http.StatusOK || s.res.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("%d", s.res.StatusCode)
	}
	if f := <-s.frames; f.comment == "" {
		t.Errorf("the first byte is no comment: %+v", f)
	}
	event, d := s.term()
	if event != "start" || d.Position != 0 || !d.Reset || !d.Live || d.Cols != worker.DefaultCols || d.Rows != worker.DefaultRows {
		t.Fatalf("%s %+v", event, d)
	}
	// The core's first paint clears the screen.
	for _, want := range []int64{7, 14} {
		if event, d = s.term(); event != "output" || d.Position != want {
			t.Fatalf("%s %+v", event, d)
		}
	}
	r.fake.Output(id, []byte("second\r\n"))
	event, d = s.term()
	if event != "output" || d.Position != 22 || d.Data != base64.StdEncoding.EncodeToString([]byte("second\r\n")) {
		t.Fatalf("%s %+v", event, d)
	}
	r.finish(t, id)
	story, _ := s.all()
	same(t, story, "end ended")
	for f := range s.frames {
		if f.comment == "" {
			t.Errorf("after end: %+v", f)
		}
	}

	late := r.open(id, "?from=14")
	if _, d := late.term(); d.Live || d.Reset || d.Position != 14 {
		t.Errorf("%+v", d)
	}
	story, _ = late.all()
	same(t, story, "output 22 second\r\n", "end ended")
}

// Wherever a stream breaks, what the app puts together is the recording's.
func TestAppTerminalResume(t *testing.T) {
	t.Parallel()
	r := terminalRig(t, 0, nil)
	id := r.start(t)
	r.finish(t, id)
	r.rewrite(t, id,
		sized(1, recording.KindOpen, 80, 24),
		out(2, "one \x1b[?1049h"),
		sized(3, recording.KindSize, 100, 30),
		out(4, "two ž "),
		recording.Record{Seq: 5, Kind: recording.KindGap, Why: "repaint"},
		out(6, "three"),
		sized(7, recording.KindSize, 120, 40),
		recording.Record{Seq: 8, Kind: recording.KindClose},
	)
	all := "one \x1b[?1049htwo ž three"
	for from := 1; from <= len(all); from++ {
		s := r.open(id, fmt.Sprintf("?from=%d", from))
		_, d := s.term()
		cols := 80
		switch {
		case from >= len(all):
			cols = 120
		case from >= len("one \x1b[?1049h"):
			cols = 100
		}
		if d.Reset || d.Position != int64(from) || d.Cols != cols {
			t.Fatalf("from %d: %+v, want %d columns", from, d, cols)
		}
		_, got := s.all()
		if string(got) != all[from:] {
			t.Errorf("from %d: %q, want %q", from, got, all[from:])
		}
	}
	whole, got := r.open(id, "").all()
	if string(got) != all {
		t.Errorf("%q", got)
	}
	same(t, whole, "start 0 true 80x24", "output 12 one \x1b[?1049h", "size 100x30", "output 19 two ž ", "gap", "output 24 three",
		"size 120x40", "end ended")
	// Last-Event-ID works like from, which counts first.
	story, _ := r.open(id, "", "Last-Event-ID", "19").all()
	same(t, story, "start 19 false 100x30", "gap", "output 24 three", "size 120x40", "end ended")
	story, _ = r.open(id, "?from=24", "Last-Event-ID", "19").all()
	same(t, story, "start 24 false 120x40", "end ended")
	// A position beyond the end can't be matched: the newest tail follows,
	// with the modes and the size from before it.
	s := r.open(id, "?from=25&tail=20")
	_, d := s.term()
	if !d.Reset || d.Position != 12 || d.Cols != 80 || d.Prelude != base64.StdEncoding.EncodeToString([]byte("\x1b[?1049h")) {
		t.Errorf("%+v", d)
	}
	for _, q := range []string{"?from=-1", "?from=x", "?tail=0", "?tail=1048577"} {
		if st, _, body := r.c.do("GET", "/app/me/workers/"+id+"/terminal"+q, nil); st != http.StatusUnprocessableEntity || body["code"] != "validation_failed" {
			t.Errorf("%s: %d %v", q, st, body)
		}
	}
	if st, _, _ := r.c.do("GET", "/app/me/workers/"+id+"/terminal", nil, "Last-Event-ID", "abc"); st != http.StatusUnprocessableEntity {
		t.Errorf("Last-Event-ID: %d", st)
	}
}

// Records that the recording lost leave a hole: a position behind it can't be
// matched. A recording that reached its limit says so.
func TestAppTerminalHolesAndLimit(t *testing.T) {
	t.Parallel()
	r := terminalRig(t, 0, nil)
	id := r.start(t)
	r.finish(t, id)
	r.rewrite(t, id, sized(1, recording.KindOpen, 80, 24), out(2, "aaaa"), out(4, "bbbb"), recording.Record{Seq: 5, Kind: recording.KindClose})
	story, _ := r.open(id, "").all()
	same(t, story, "start 0 true 80x24", "output 4 aaaa", "gap", "output 8 bbbb", "end ended")
	story, _ = r.open(id, "?from=4").all()
	same(t, story, "start 4 false 80x24", "gap", "output 8 bbbb", "end ended")
	story, _ = r.open(id, "?from=5").all()
	same(t, story, "start 0 true 80x24", "output 4 aaaa", "gap", "output 8 bbbb", "end ended")

	// What was lost just before a size record at the app's position is told.
	r.rewrite(t, id, sized(1, recording.KindOpen, 80, 24), out(2, "aaaa"), sized(4, recording.KindSize, 100, 30), out(5, "bbbb"),
		recording.Record{Seq: 6, Kind: recording.KindClose})
	story, _ = r.open(id, "?from=4").all()
	same(t, story, "start 4 false 80x24", "gap", "size 100x30", "output 8 bbbb", "end ended")

	r.rewrite(t, id, sized(1, recording.KindOpen, 80, 24), out(2, "aaaa"), recording.Record{Seq: 9, Kind: recording.KindTrunc, Why: "quota"},
		recording.Record{Seq: 10, Kind: recording.KindClose})
	story, _ = r.open(id, "").all()
	same(t, story, "start 0 true 80x24", "output 4 aaaa", "end full")
	story, _ = r.open(id, "?from=4").all()
	same(t, story, "start 4 false 80x24", "end full")
}

// A live recording that reaches its limit ends the stream, although the worker
// goes on.
func TestAppTerminalFull(t *testing.T) {
	t.Parallel()
	r := terminalRig(t, 20*time.Millisecond, func(c *worker.Config) { c.MaxRecordingBytes = 4 << 10 })
	id := r.start(t)
	s := r.open(id, "")
	s.term()
	noise := make([]byte, 32<<10)
	rng := rand.NewChaCha8([32]byte{1})
	_, _ = rng.Read(noise)
	r.fake.Output(id, noise)
	story, _ := s.all()
	if story[len(story)-1] != "end full" {
		t.Errorf("%v", story)
	}
	if in, err := r.m.Get(id); err != nil || !in.Live() {
		t.Errorf("the worker: %+v, %v", in, err)
	}
}

// A reader that fell far behind starts anew in the same stream, and one that is
// far behind at a new request too.
func TestAppTerminalFarBehind(t *testing.T) {
	t.Parallel()
	r := terminalRig(t, 20*time.Millisecond, nil)
	id := r.start(t)
	r.fake.Output(id, []byte("start\r\n"))
	stored(t, r.m, id, "start")
	big := bytes.Repeat([]byte("0123456789abcde\n"), 1<<17) // 2 MiB
	api.SetAppTerminalBegun(r.deps, func() {
		api.SetAppTerminalBegun(r.deps, nil)
		// The viewer's queue is full before the output comes: it misses all.
		for range recording.DefaultViewerBuffer {
			r.m.Hub().Publish(id, recording.Record{Seq: 1, Kind: recording.KindMarker})
		}
		r.fake.Output(id, big)
		r.fake.Output(id, []byte("last"))
		stored(t, r.m, id, "last")
	})
	s := r.open(id, "")
	for range 3 { // start, the first paint and the line
		s.term()
	}
	event, d := s.term()
	if event != "start" || !d.Reset || d.Position <= 1<<20 {
		t.Fatalf("%s %d %t", event, d.Position, d.Reset)
	}
	r.finish(t, id)
	story, got := s.all()
	whole := append([]byte("\x1b[H\x1b[2Jstart\r\n"), append(big, "last"...)...)
	if !bytes.HasSuffix(whole, got) || len(got) > 256<<10+4 || int64(len(whole)-len(got)) != d.Position {
		t.Errorf("%d bytes from %d: %v", len(got), d.Position, story[len(story)-1])
	}

	// More than 1 MiB missed: anew. Less: what was missed, in pieces.
	_, d = r.open(id, "?from=7").term()
	if !d.Reset {
		t.Errorf("%+v", d)
	}
	from := len(whole) - 300<<10
	s = r.open(id, fmt.Sprintf("?from=%d", from))
	_, d = s.term()
	if d.Reset {
		t.Errorf("%+v", d)
	}
	if _, got = s.all(); !bytes.Equal(got, whole[from:]) {
		t.Errorf("%d bytes, want %d", len(got), len(whole)-from)
	}
}

// What has no terminal says so, and another operator's worker is unknown.
func TestAppTerminalErrors(t *testing.T) {
	t.Parallel()
	r := terminalRig(t, 0, nil)
	id := r.start(t)
	_, reader := operatorAccount(t, r.c, "remy", "", []rbac.Permission{{Object: "app", Action: "read"}})
	_, without := operatorAccount(t, r.c, "wren", "", []rbac.Permission{{Object: "workers", Action: "read"}})
	check := func(who *client, path string, status int, code string) {
		t.Helper()
		if st, _, body := who.do("GET", path, nil); st != status || body["code"] != code {
			t.Errorf("%s: %d %v, want %d %s", path, st, body["code"], status, code)
		}
	}
	path := func(op, id string) string { return "/app/" + op + "/workers/" + id + "/terminal" }
	if s := reader.events(path("me", id)); s.res.StatusCode != http.StatusOK {
		t.Errorf("app:read alone: %d", s.res.StatusCode)
	}
	check(without, path("me", id), http.StatusForbidden, "forbidden")
	check(reader, path("other", id), http.StatusNotFound, "not_found")
	check(r.c, path("me", "w-01j00000000000000000000000"), http.StatusNotFound, "worker_unknown")
	check(r.c, path("me", "nonsense"), http.StatusNotFound, "worker_unknown")

	// Another operator's worker, and one of a job the log doesn't have.
	for _, spec := range []worker.Spec{{Operator: "other", Thread: "t-1", Goal: "x"}, {Operator: "me", Thread: "t-2", Goal: "x"}} {
		in, err := r.m.Start(t.Context(), spec)
		if err != nil {
			t.Fatal(err)
		}
		check(r.c, path("me", in.ID), http.StatusNotFound, "worker_unknown")
	}

	release := api.HoldRecordingReads(r.deps, 10*time.Millisecond)
	check(r.c, path("me", id), http.StatusServiceUnavailable, "unavailable")
	release()

	r.finish(t, id)
	if err := os.RemoveAll(r.m.RecordingDir(id)); err != nil {
		t.Fatal(err)
	}
	check(r.c, path("me", id), http.StatusGone, "terminal_gone")
	if _, err := r.m.Forget([]string{"t-1"}); err != nil {
		t.Fatal(err)
	}
	check(r.c, path("me", id), http.StatusGone, "terminal_gone")
}

// A fifth terminal ends the oldest terminal and no event stream.
func TestAppTerminalPlaces(t *testing.T) {
	t.Parallel()
	r := terminalRig(t, 0, nil)
	id := r.start(t)
	events := r.c.events("/app/me/events?cursor=0-0&inner=true")
	events.untilReady()
	var open []*stream
	for range 4 {
		s := r.open(id, "")
		s.term()
		open = append(open, s)
	}
	r.open(id, "").term()
	open[0].end("replaced")
	if n := api.AppTerminals(r.deps, "me"); n != 4 {
		t.Errorf("%d terminal places", n)
	}
	if n := api.AppStreams(r.deps, "me"); n != 1 {
		t.Errorf("%d event streams", n)
	}
}

// A resume at the end of a live terminal sends only what comes after it: output,
// or just the end.
func TestAppTerminalResumeAtTheEnd(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		output string
		want   []string
	}{
		"then output":  {"second\r\n", []string{"output 22 second\r\n", "end ended"}},
		"then the end": {"", []string{"end ended"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := terminalRig(t, 0, nil)
			id := r.start(t)
			r.fake.Output(id, []byte("first\r\n"))
			stored(t, r.m, id, "first")
			s := r.open(id, "?from=14")
			if _, d := s.term(); d.Reset || !d.Live || d.Position != 14 {
				t.Fatalf("%+v", d)
			}
			if tt.output != "" {
				r.fake.Output(id, []byte(tt.output))
				stored(t, r.m, id, "second")
			}
			r.finish(t, id)
			story, _ := s.all()
			same(t, story, tt.want...)
		})
	}
	t.Run("of an empty recording", func(t *testing.T) {
		t.Parallel()
		r := terminalRig(t, 0, nil)
		id := r.start(t)
		r.finish(t, id)
		r.rewrite(t, id, sized(1, recording.KindOpen, 80, 24), sized(2, recording.KindClose, 0, 0))
		story, _ := r.open(id, "?from=0").all()
		same(t, story, "start 0 true 80x24", "end ended")
		story, _ = r.open(id, "?from=5").all()
		same(t, story, "start 0 true 80x24", "end ended")
	})
}

// A recorder that gave up with nothing stored, while the worker goes on, ends
// the stream: the app asks again.
func TestAppTerminalRecorderGivesUp(t *testing.T) {
	t.Parallel()
	var dir string
	r := terminalRig(t, 0, func(c *worker.Config) { dir = c.Dir })
	// No recording can be made.
	if err := os.RemoveAll(filepath.Join(dir, "recordings")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "no", "such"), filepath.Join(dir, "recordings")); err != nil {
		t.Fatal(err)
	}
	in, err := r.m.Start(t.Context(), worker.Spec{Operator: "me", Thread: "t-1", Goal: "plant"})
	if err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the recorder to give up", func() bool { return !r.m.Recording(in.ID) })
	s := r.open(in.ID, "")
	got := make(chan []string, 1)
	go func() {
		story, _ := s.all()
		got <- story
	}()
	select {
	case story := <-got:
		same(t, story, "end error")
	case <-time.After(10 * time.Second):
		t.Fatal("only heartbeats")
	}
}

// A stop of wisp ends an open terminal stream, also one that waits for its turn
// to read, and a revoked token ends one.
func TestAppTerminalEnds(t *testing.T) {
	t.Parallel()
	for name, waits := range map[string]bool{"idle": false, "waiting to read": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := terminalRig(t, 0, nil)
			id := r.start(t)
			var release func()
			if waits {
				api.SetAppTerminalBegun(r.deps, func() {
					api.SetAppTerminalBegun(r.deps, nil)
					release = api.HoldRecordingReads(r.deps, time.Minute)
					// The viewer misses records, so it has to read.
					for range recording.DefaultViewerBuffer + 1 {
						r.m.Hub().Publish(id, recording.Record{Seq: 1 << 40, Kind: recording.KindMarker})
					}
				})
			}
			addr, stop, done := serveStreams(t, r.deps)
			s := openStream(t, http.DefaultClient, "http://"+addr+api.Prefix+"/app/me/workers/"+id+"/terminal",
				"Authorization", "Bearer "+r.c.token)
			s.term()
			if waits {
				time.Sleep(100 * time.Millisecond) // until it waits for its turn
			}
			stop()
			for {
				if event, d := s.term(); event == "end" {
					if d.Reason != "closing" {
						t.Errorf("end %q", d.Reason)
					}
					break
				}
			}
			select {
			case err := <-done:
				if err != nil {
					t.Error(err)
				}
			case <-time.After(10 * time.Second):
				t.Error("the server didn't stop")
			}
			if release != nil {
				release()
			}
		})
	}
	t.Run("token revoked", func(t *testing.T) {
		t.Parallel()
		r := terminalRig(t, 0, nil)
		api.SetAppStreamTimes(r.deps, 20*time.Millisecond, 0, 0)
		id := r.start(t)
		account, phone := operatorAccount(t, r.c, "olive", "", nil)
		s := phone.events("/app/me/workers/" + id + "/terminal")
		s.term()
		if err := r.c.sign.RevokeTokens(t.Context(), account); err != nil {
			t.Fatal(err)
		}
		for {
			if event, d := s.term(); event == "end" {
				if d.Reason != "unauthenticated" {
					t.Errorf("end %q", d.Reason)
				}
				return
			}
		}
	})
}

// A read of a recording ends when the stream does.
func TestReadsUntil(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	fsys := api.ReadsUntil(ctx, fstest.MapFS{"a": {Data: []byte("abcdef")}})
	f, err := fsys.Open("a")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Read(make([]byte, 3)); err != nil {
		t.Fatal(err)
	}
	cancel()
	if _, err := f.Read(make([]byte, 3)); !errors.Is(err, context.Canceled) {
		t.Errorf("read: %v", err)
	}
	if _, err := fsys.Open("a"); !errors.Is(err, context.Canceled) {
		t.Errorf("open: %v", err)
	}
	if _, err := fs.ReadDir(fsys, "."); !errors.Is(err, context.Canceled) {
		t.Errorf("list: %v", err)
	}
}
