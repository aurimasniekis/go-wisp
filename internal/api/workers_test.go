package api_test

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/herdr/core"
	"github.com/aurimasniekis/go-x/herdr/core/coretest"
	"github.com/aurimasniekis/go-x/term/recording"

	"github.com/aurimasniekis/go-wisp/internal/api"
	"github.com/aurimasniekis/go-wisp/internal/worker"
)

func newWorkers(t *testing.T) (*worker.Manager, *coretest.Core) {
	t.Helper()
	fake := coretest.New(t)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m, err := worker.Open(t.Context(), worker.Config{Dir: dir, Hook: []string{"/bin/wisp"}, Core: fake.Client(t.Context()),
		StopGrace: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	return m, fake
}

// stored waits until the recording holds text.
func stored(t *testing.T, m *worker.Manager, id, text string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		m.Flush(id)
		res, err := recording.Read(os.DirFS(m.RecordingDir(id)), 0)
		if err == nil {
			var out strings.Builder
			for _, r := range res.Records {
				out.Write(r.Data)
			}
			if strings.Contains(out.String(), text) {
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("the recording never held %q", text)
}

// opened waits until the recorder is attached: the first paint is stored. The
// open record comes before the attach, and output in between is not recorded.
func opened(t *testing.T, m *worker.Manager, id string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		m.Flush(id)
		res, err := recording.Read(os.DirFS(m.RecordingDir(id)), 0)
		if err == nil && slices.ContainsFunc(res.Records, func(r recording.Record) bool { return r.Kind == recording.KindOutput }) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the recorder never attached")
}

type sseEvent struct {
	name string
	data string
}

func readEvents(t *testing.T, body io.Reader, out chan<- sseEvent) {
	t.Helper()
	sc := bufio.NewScanner(body)
	sc.Buffer(make([]byte, 1<<20), 4<<20)
	var ev sseEvent
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "event: "):
			ev.name = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			ev.data += strings.TrimPrefix(line, "data: ")
		case line == "":
			if ev.name != "" {
				out <- ev
			}
			ev = sseEvent{}
		}
	}
	close(out)
}

func TestWorkers(t *testing.T) {
	m, fake := newWorkers(t)
	c := newServerWith(t, func(d *api.Deps) { d.Workers = m })
	in, err := m.Start(t.Context(), worker.Spec{Operator: "me", Thread: "t-1", Goal: "fix the build"})
	if err != nil {
		t.Fatal(err)
	}
	opened(t, m, in.ID)
	fake.Output(in.ID, []byte("first line\r\n"))
	stored(t, m, in.ID, "first line")

	code, _, out := c.do(http.MethodGet, "/workers", nil)
	if items, _ := out["items"].([]any); code != http.StatusOK || len(items) != 1 {
		t.Fatalf("list: %d %v", code, out)
	}
	code, _, out = c.do(http.MethodGet, "/workers/"+in.ID, nil)
	if code != http.StatusOK || out["goal"] != "fix the build" || out["thread"] != "t-1" {
		t.Fatalf("get: %d %v", code, out)
	}
	if code, _, _ := c.do(http.MethodGet, "/workers/w-nope", nil); code != http.StatusNotFound {
		t.Fatalf("unknown: %d", code)
	}
	code, _, out = c.do(http.MethodGet, "/workers/"+in.ID+"/recording", nil)
	if code != http.StatusOK {
		t.Fatalf("recording: %d %v", code, out)
	}
	var text strings.Builder
	for _, r := range out["records"].([]any) {
		if d, ok := r.(map[string]any)["d"].(string); ok {
			b, _ := base64.StdEncoding.DecodeString(d)
			text.Write(b)
		}
	}
	if !strings.Contains(text.String(), "first line") {
		t.Fatalf("records lack the output: %v", out)
	}

	// The stream: the tail, then live records, then the end.
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, c.srv.URL+api.Prefix+"/workers/"+in.ID+"/recording/stream", nil)
	req.Header.Set("Authorization", "Bearer "+c.token)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("stream: %d", res.StatusCode)
	}
	evs := make(chan sseEvent, 64)
	go readEvents(t, res.Body, evs)
	next := func() sseEvent {
		t.Helper()
		select {
		case ev := <-evs:
			return ev
		case <-time.After(10 * time.Second):
			t.Fatal("no event")
		}
		return sseEvent{}
	}
	ev := next()
	var tail api.RecordingTail
	if err := json.Unmarshal([]byte(ev.data), &tail); ev.name != "tail" || err != nil || !tail.Live || len(tail.Records) == 0 {
		t.Fatalf("first event: %s %s", ev.name, ev.data)
	}
	fake.Output(in.ID, []byte("second line\r\n"))
	var live strings.Builder
	for !strings.Contains(live.String(), "second line") {
		ev = next()
		if ev.name != "record" {
			t.Fatalf("event: %s %s", ev.name, ev.data)
		}
		var r recording.Record
		if err := json.Unmarshal([]byte(ev.data), &r); err != nil {
			t.Fatal(err)
		}
		live.Write(r.Data)
	}
	code0 := 0
	fake.Finish(in.ID, core.TerminalEnd{Reason: core.ReasonExited, ExitCode: &code0})
	for {
		ev = next()
		if ev.name == "end" {
			break
		}
	}

	// The download.
	req, _ = http.NewRequestWithContext(t.Context(), http.MethodGet, c.srv.URL+api.Prefix+"/workers/"+in.ID+"/recording/asciicast", nil)
	req.Header.Set("Authorization", "Bearer "+c.token)
	res2, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res2.Body.Close()
	cast, _ := io.ReadAll(res2.Body)
	first, _, _ := strings.Cut(string(cast), "\n")
	if res2.StatusCode != http.StatusOK || !strings.Contains(first, `"version":3`) || !strings.Contains(string(cast), "second line") {
		t.Fatalf("asciicast: %d %s", res2.StatusCode, cast)
	}

	// A late viewer of an ended worker gets the tail and the end.
	req, _ = http.NewRequestWithContext(t.Context(), http.MethodGet, c.srv.URL+api.Prefix+"/workers/"+in.ID+"/recording/stream", nil)
	req.Header.Set("Authorization", "Bearer "+c.token)
	res3, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res3.Body.Close()
	all, _ := io.ReadAll(res3.Body)
	if !strings.Contains(string(all), "event: tail") || !strings.Contains(string(all), "event: end") || !strings.Contains(string(all), `"live":false`) {
		t.Fatalf("late stream: %s", all)
	}
}

func TestWorkersOff(t *testing.T) {
	c := newServer(t)
	if code, _, _ := c.do(http.MethodGet, "/workers", nil); code != http.StatusServiceUnavailable {
		t.Fatalf("list without workers: %d", code)
	}
}

func TestWorkerTakeover(t *testing.T) {
	m, fake := newWorkers(t)
	c := newServerWith(t, func(d *api.Deps) { d.Workers = m })
	in, err := m.Start(t.Context(), worker.Spec{Operator: "me", Thread: "t-1", Goal: "fix the build"})
	if err != nil {
		t.Fatal(err)
	}
	if code, _, _ := c.do(http.MethodPost, "/workers/"+in.ID+"/input", map[string]any{"data": "x"}); code != http.StatusPreconditionFailed {
		t.Fatalf("input without a takeover: %d", code)
	}
	code, _, out := c.do(http.MethodPost, "/workers/"+in.ID+"/takeover", nil)
	if code != http.StatusOK || out["taken_by"] == nil || out["taken_by"] == "" {
		t.Fatalf("takeover: %d %v", code, out)
	}
	if code, _, _ := c.do(http.MethodPost, "/workers/"+in.ID+"/takeover", nil); code != http.StatusConflict {
		t.Fatalf("a second takeover: %d", code)
	}
	if code, _, out := c.do(http.MethodPost, "/workers/"+in.ID+"/input", map[string]any{"data": "git status\r"}); code != http.StatusNoContent {
		t.Fatalf("input: %d %v", code, out)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		typed, _ := fake.Typed(in.ID)
		if strings.Contains(string(typed), "git status\r") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("typed %q", typed)
		}
		time.Sleep(10 * time.Millisecond)
	}
	code, _, out = c.do(http.MethodPost, "/workers/"+in.ID+"/handback", nil)
	if code != http.StatusOK || out["taken_by"] != nil {
		t.Fatalf("handback: %d %v", code, out)
	}
}
