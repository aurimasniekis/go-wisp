package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/cookiejar"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audio"
	"github.com/aurimasniekis/go-x/oggopus"
	"github.com/aurimasniekis/go-x/speech"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aurimasniekis/go-wisp/internal/assistant"
	"github.com/aurimasniekis/go-wisp/internal/brain"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/live"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/secrets"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/store/storetest"
	"github.com/aurimasniekis/go-wisp/internal/voice"
)

// pathWait bounds every wait of the whole path, far above what each takes.
const pathWait = 30 * time.Second

// gate holds a model until the test has seen what it wants to see meanwhile.
type gate struct {
	once sync.Once
	ch   chan struct{}
}

func newGate() *gate { return &gate{ch: make(chan struct{})} }

func (g *gate) open() { g.once.Do(func() { close(g.ch) }) }

func (g *gate) wait(ctx context.Context) {
	select {
	case <-g.ch:
	case <-ctx.Done():
	}
}

var (
	pathMessage = regexp.MustCompile(`<msg id="(m\d+)" source="([^"]+)"[^>]*>([^<]*)</msg>`)
	pathNote    = regexp.MustCompile(`<note id="(n\d+)"[^>]*>([^<]*)</note>`)
)

// What is said on the way.
const (
	pathFile     = "Keep this file"
	pathJob      = "Clean up the logs"
	pathQuestion = "Delete the old logs?"
	pathYes      = "Yes, delete them"
	pathDone     = "The old logs are gone."
	pathHeard    = "Water the roses."
	pathSpoken   = "I will remind you about the roses."
	pathWeb      = "Hello from the web chat"
	pathClock    = "What does the clock say?"
	pathTime     = "It is noon."
)

// pathFront is the Front's model.
type pathFront struct{ hold *gate }

func (f pathFront) start(context.Context, string, string) (front.Session, error) { return f, nil }

func (f pathFront) Turn(ctx context.Context, env string) (front.Answer, error) {
	var out strings.Builder
	for _, n := range pathNote.FindAllStringSubmatch(env, -1) {
		// Sent to Telegram, as the Front does with news: the job's home moves it.
		text, _, _ := strings.Cut(n[2], "\n")
		fmt.Fprintf(&out, `<send to="telegram_chat" re=%q>%s</send>`, n[1], text)
	}
	for _, m := range pathMessage.FindAllStringSubmatch(env, -1) {
		id, source, text := m[1], m[2], m[3]
		switch {
		case strings.HasPrefix(text, pathFile):
			f.hold.wait(ctx)
			fmt.Fprintf(&out, `<reply to="ios_client" re=%q>Kept.</reply>`, id)
		case text == pathJob, text == pathClock:
			fmt.Fprintf(&out, `<reply to="ios_client" re=%[1]q>On it.</reply><task re=%[1]q>%[2]s</task>`, id, text)
		case text == pathYes:
			fmt.Fprintf(&out, `<none re=%[1]q why="handed over"/><task re=%[1]q thread="t1">%[2]s</task>`, id, text)
		case source == "ios_client_voice":
			fmt.Fprintf(&out, `<reply to="ios_client_voice" re=%q>%s</reply>`, id, pathSpoken)
		default:
			fmt.Fprintf(&out, `<reply to=%q re=%q>Hello.</reply>`, source, id)
		}
	}
	return front.Answer{Raw: out.String(), SessionID: "s1", Model: "test"}, ctx.Err()
}

func (pathFront) Close() error { return nil }

// pathBrain is the brain's model: its job asks, and then does as answered.
type pathBrain struct{ hold *gate }

func (b pathBrain) Start(ctx context.Context, spec brain.StartSpec) (brain.Conversation, error) {
	if spec.Servers["brain"] == nil {
		return pathJobTurns{}, nil // the advisor
	}
	ct, st := mcp.NewInMemoryTransports()
	if _, err := spec.Servers["brain"].Connect(ctx, st, nil); err != nil {
		return nil, err
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "fake", Version: "v0"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		return nil, err
	}
	return pathJobTurns{hold: b.hold, cs: cs}, nil
}

type pathJobTurns struct {
	hold *gate
	cs   *mcp.ClientSession
}

func (j pathJobTurns) Turn(ctx context.Context, env string, ended func(brain.ToolCall)) (brain.TurnResult, error) {
	if j.cs == nil {
		<-ctx.Done()
		return brain.TurnResult{}, ctx.Err()
	}
	j.hold.wait(ctx)
	tool, args := "ask", map[string]any{"question": pathQuestion, "wait_minutes": 30}
	if strings.Contains(env, pathYes) {
		if strings.Contains(env, pathQuestion) {
			return brain.TurnResult{}, errors.New("the yes did not answer the question: it is still open")
		}
		tool, args = "note", map[string]any{"kind": "tell", "text": pathDone}
	}
	if strings.Contains(env, pathClock) {
		ended(brain.ToolCall{ID: "c1", Name: "Bash", Input: json.RawMessage(`{"command":"date"}`), Output: "12:00", At: time.Now(), DurationMS: 5})
		tool, args = "note", map[string]any{"kind": "tell", "text": pathTime}
	}
	r, err := j.cs.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	if err == nil && r.IsError {
		err = fmt.Errorf("%s: %s", tool, r.Content[0].(*mcp.TextContent).Text)
	}
	return brain.TurnResult{SessionID: "b1", Model: "test"}, errors.Join(err, ctx.Err())
}

func (j pathJobTurns) Close() error {
	if j.cs == nil {
		return nil
	}
	return j.cs.Close()
}

// pathTelegram stands in for the Telegram gateway and keeps what it is sent.
type pathTelegram struct {
	mu  sync.Mutex
	got []string
}

func (*pathTelegram) Channel() string { return "telegram" }

func (g *pathTelegram) Deliver(_ context.Context, _ persona.Operator, d front.Delivery, _ string) error {
	g.mu.Lock()
	g.got = append(g.got, d.Text)
	g.mu.Unlock()
	d.Arrived(d.Target)
	return nil
}

func (g *pathTelegram) sent() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.got)
}

// pathSpeech is a speech provider that makes no request.
type pathSpeech struct{}

func (pathSpeech) Transcribe(context.Context, audio.PCM) (speech.Transcript, error) {
	return speech.Transcript{Text: pathHeard}, nil
}

func (pathSpeech) Synthesize(_ context.Context, text string) (*speech.Line, error) {
	return &speech.Line{Text: text, Audio: pathTone()}, nil
}

func pathTone() audio.PCM {
	s := make([]int16, 16000)
	for i := range s {
		s[i] = int16(8000 * math.Sin(2*math.Pi*440*float64(i)/16000))
	}
	return audio.PCM{Rate: 16000, Samples: s}
}

var registerPathSpeech = sync.OnceFunc(func() {
	voice.RegisterTTS("apppath", voice.TTSProvider{Line: func(voice.TTS, string) (speech.Synthesizer, error) { return pathSpeech{}, nil }})
	voice.RegisterSTT("apppath", voice.STTProvider{Recording: func(voice.STT, string) (speech.Transcriber, error) { return pathSpeech{}, nil }})
})

// The shapes of docs/ios-app.md, as far as the path looks at them.
type (
	pathRow struct {
		ID       int64  `json:"id"`
		Rev      int64  `json:"rev"`
		Kind     string `json:"kind"`
		From     string `json:"from"`
		Via      string `json:"via"`
		Text     string `json:"text"`
		ClientID string `json:"client_id"`
		ReplyTo  int64  `json:"reply_to"`
		State    string `json:"state"`
		Progress string `json:"progress"`
		File     *struct {
			ID   string `json:"id"`
			Kind string `json:"kind"`
		} `json:"file"`
		Transcript *struct {
			State string `json:"state"`
		} `json:"transcript"`
	}
	pathEvent struct {
		name string
		// Cursor is the envelope's; Data is the row, marker or progress, and
		// for end the whole event.
		Cursor string          `json:"cursor"`
		Data   json.RawMessage `json:"data"`
		Reason string          `json:"reason"`
	}
	pathProgress struct {
		ID      string `json:"id"`
		State   string `json:"state"`
		Holds   bool   `json:"holds"`
		Message int64  `json:"message"`
	}
	pathRead struct {
		ReadUpTo  int64 `json:"read_up_to"`
		TakenUpTo int64 `json:"taken_up_to"`
		Unread    int   `json:"unread"`
	}
)

// appPath is one wisp serve after another over one data directory, and the
// app that talks to it.
type appPath struct {
	t           *testing.T
	db, base    string
	token       string
	stop        func()
	next        int64 // the last client id
	cursor      string
	inner       bool // the stream asks for inner rows
	events      chan pathEvent
	closeStream func()
}

func (p *appPath) serve() {
	t := p.t
	ctx, cancel := context.WithCancel(context.Background())
	var stdout syncBuffer
	done := make(chan error, 1)
	go func() {
		done <- serveCmd(ctx, []string{"--db", p.db, "--addr", "127.0.0.1:0", "--playground=false"}, &stdout)
	}()
	p.stop = sync.OnceFunc(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("serve: %v", err)
			}
		case <-time.After(pathWait):
			t.Error("serve didn't stop")
		}
	})
	t.Cleanup(p.stop)
	eventually(t, "address from serve", func() bool {
		_, after, ok := strings.Cut(stdout.String(), "wisp console on ")
		if ok {
			p.base, _, _ = strings.Cut(after, " ")
		}
		return ok
	})
}

// do makes a request with the app's token and returns the status and body.
func (p *appPath) do(method, path string, body []byte, header ...string) (int, []byte) {
	t := p.t
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), pathWait)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, p.base+"/api/v1"+path, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+p.token)
	req.Header.Set("Content-Type", "application/json")
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	res, err := http.DefaultClient.Do(req) //nolint:gosec // the test's own server
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, b
}

// get decodes a request's answer into out, which must have the status.
func (p *appPath) get(status int, out any, method, path string, body []byte, header ...string) []byte {
	p.t.Helper()
	code, b := p.do(method, path, body, header...)
	if code != status {
		p.t.Fatalf("%s %s: %d %s, want %d", method, path, code, b, status)
	}
	if out != nil {
		if err := json.Unmarshal(b, out); err != nil {
			p.t.Fatalf("%s %s: %v in %s", method, path, err, b)
		}
	}
	return b
}

// open starts the event stream at the cursor, and returns once it is ready,
// with the events that came before that.
func (p *appPath) open() []pathEvent {
	t := p.t
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	query := "?cursor=" + p.cursor
	if p.inner {
		query += "&inner=true"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.base+"/api/v1/app/me/events"+query, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+p.token)
	res, err := http.DefaultClient.Do(req) //nolint:gosec,bodyclose // closed by closeStream
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != http.StatusOK {
		t.Fatalf("events: %d", res.StatusCode)
	}
	events, read := make(chan pathEvent, 1000), make(chan struct{})
	go func() {
		defer close(read)
		defer close(events)
		lines := bufio.NewScanner(res.Body)
		lines.Buffer(nil, 1<<20)
		var name string
		for lines.Scan() {
			if v, ok := strings.CutPrefix(lines.Text(), "event: "); ok {
				name = v
			}
			v, ok := strings.CutPrefix(lines.Text(), "data: ")
			if !ok {
				continue
			}
			e := pathEvent{name: name}
			if err := json.Unmarshal([]byte(v), &e); err != nil {
				t.Errorf("event %s: %v in %s", name, err, v)
			}
			events <- e
		}
	}()
	p.events = events
	p.closeStream = func() { cancel(); _ = res.Body.Close(); <-read }
	var before []pathEvent
	p.until("ready", func(e pathEvent) bool {
		if e.name != "ready" {
			before = append(before, e)
		}
		return e.name == "ready"
	})
	return before
}

// until takes events from the stream until one is ok, keeping the cursor.
func (p *appPath) until(what string, ok func(pathEvent) bool) pathEvent {
	p.t.Helper()
	late := time.After(pathWait)
	for {
		select {
		case e, open := <-p.events:
			if !open {
				p.t.Fatalf("the stream ended before %s", what)
			}
			if e.Cursor != "" {
				p.cursor = e.Cursor
			}
			if ok(e) {
				return e
			}
		case <-late:
			p.t.Fatalf("no %s", what)
		}
	}
}

func decodeAs[T any](t *testing.T, e pathEvent) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(e.Data, &v); err != nil {
		t.Fatalf("event %s: %v in %s", e.name, err, e.Data)
	}
	return v
}

// row waits for a message event whose row is ok.
func (p *appPath) row(what string, ok func(pathRow) bool) pathRow {
	p.t.Helper()
	var r pathRow
	p.until(what, func(e pathEvent) bool {
		if e.name != "message" {
			return false
		}
		r = decodeAs[pathRow](p.t, e)
		return ok(r)
	})
	return r
}

// rows waits for a message event for each of the wanted rows, in whatever
// order they come, and returns the rows in the order they were asked for.
func (p *appPath) rows(what string, ok ...func(pathRow) bool) []pathRow {
	p.t.Helper()
	got := make([]pathRow, len(ok))
	found := make([]bool, len(ok))
	p.until(what, func(e pathEvent) bool {
		if e.name != "message" {
			return false
		}
		r := decodeAs[pathRow](p.t, e)
		for i, is := range ok {
			if !found[i] && is(r) {
				got[i], found[i] = r, true
			}
		}
		return !slices.Contains(found, false)
	})
	return got
}

// progress waits for a progress event in the state.
func (p *appPath) progress(state string) pathProgress {
	p.t.Helper()
	var v pathProgress
	p.until("progress "+state, func(e pathEvent) bool {
		if e.name != "progress" {
			return false
		}
		v = decodeAs[pathProgress](p.t, e)
		return v.State == state
	})
	return v
}

func says(text string) func(pathRow) bool {
	return func(r pathRow) bool { return r.From == "assistant" && r.Text == text }
}

func done(id int64) func(pathRow) bool {
	return func(r pathRow) bool { return r.ID == id && r.State == "done" }
}

// message is the body of a send with a new client id.
func (p *appPath) message(fields map[string]any) []byte {
	p.next++
	m := map[string]any{"client_id": strconv.FormatInt(p.next, 10), "written_at": time.Now().UTC().Format(time.RFC3339)}
	for k, v := range fields {
		m[k] = v
	}
	b, err := json.Marshal(m)
	if err != nil {
		p.t.Fatal(err)
	}
	return b
}

// send sends a message and returns its row's id.
func (p *appPath) send(fields map[string]any) int64 {
	p.t.Helper()
	var a struct{ ID int64 }
	p.get(http.StatusCreated, &a, http.MethodPost, "/app/me/messages", p.message(fields))
	return a.ID
}

// upload uploads a file and returns its id.
func (p *appPath) upload(meta string, data []byte) string {
	p.t.Helper()
	header := []string{"X-Wisp-File", base64.RawURLEncoding.EncodeToString([]byte(meta))}
	p.get(http.StatusNoContent, nil, http.MethodPost, "/app/me/files/check", fmt.Appendf(nil, `{"size":%d}`, len(data)), header...)
	var f struct{ ID string }
	p.get(http.StatusCreated, &f, http.MethodPost, "/app/me/files", data, append(header, "Content-Type", "application/octet-stream")...)
	return f.ID
}

// console signs in as the console does and returns how to ask with that
// session.
func (p *appPath) console(user, password string) func(method, path, body string) (int, []byte) {
	t := p.t
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client, csrf := &http.Client{Jar: jar, Timeout: pathWait}, ""
	ask := func(method, path, body string) (int, []byte) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, p.base+"/api/v1/auth"+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		// --addr named port 0, so sign-in's expected origin does too.
		req.Header.Set("Origin", "http://127.0.0.1:0")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-CSRF-Token", csrf)
		res, err := client.Do(req) //nolint:gosec // the test's own server
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = res.Body.Close() }()
		b, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		return res.StatusCode, b
	}
	if code, b := ask(http.MethodPost, "/login", fmt.Sprintf(`{"username":%q,"password":%q}`, user, password)); code != http.StatusOK {
		t.Fatalf("login: %d %s", code, b)
	}
	code, b := ask(http.MethodGet, "/me", "")
	var me struct {
		CSRF string `json:"csrf_token"`
	}
	if err := json.Unmarshal(b, &me); code != http.StatusOK || err != nil || me.CSRF == "" {
		t.Fatalf("me: %d %v", code, err)
	}
	csrf = me.CSRF
	return ask
}

// TestAppWholePath is the walk-through of docs/ios-app.md as one test, with a
// job's question and a restart in the middle, against wisp serve itself.
func TestAppWholePath(t *testing.T) {
	// Nothing of this machine's: no claude, no docker, a key of the test's own.
	t.Setenv("PATH", t.TempDir())
	t.Setenv(EnvSecretsDir, "")
	t.Setenv(secrets.EnvKEKFile, "")
	t.Setenv(secrets.EnvKEK, base64.StdEncoding.EncodeToString(randomBytes(32)))
	t.Setenv("APPPATH_KEY", "none")
	registerPathSpeech()

	frontHold, brainHold := newGate(), newGate()
	telegram := &pathTelegram{}
	start, gateways := startAssistant, standIns
	t.Cleanup(func() { startAssistant, standIns = start, gateways })
	standIns = []live.Gateway{telegram}
	startAssistant = func(ctx context.Context, d setup.Data, o assistant.Options) (*assistant.Assistant, error) {
		o.FrontStart = pathFront{frontHold}.start
		o.StartBrain = func(context.Context, setup.Data, assistant.Lookup) (brain.Engine, func() error, error) {
			return pathBrain{brainHold}, func() error { return nil }, nil
		}
		return assistant.Start(ctx, d, o)
	}

	p := &appPath{t: t, db: filepath.Join(t.TempDir(), "wisp.db")}
	storetest.Seed(t, p.db)
	seedPath(t, p.db)
	const password = "correct horse battery staple"
	if err := accountCmd(t.Context(), []string{"add", "sam", "--password-stdin", "--db", p.db}, strings.NewReader(password+"\n"), io.Discard); err != nil {
		t.Fatal(err)
	}
	p.serve()
	// Held models are let go before serve is stopped, whatever failed.
	t.Cleanup(func() { frontHold.open(); brainHold.open() })

	// A token as the console's API tokens page issues it.
	ask := p.console("sam", password)
	code, b := ask(http.MethodPost, "/tokens", `{"name":"phone","permissions":[{"object":"app","action":"read"},{"object":"app","action":"write"},{"object":"chat","action":"read"},{"object":"chat","action":"write"}]}`)
	var issued struct{ Token, ID string }
	if err := json.Unmarshal(b, &issued); code/100 != 2 || err != nil || issued.Token == "" {
		t.Fatalf("token: %d %v %s", code, err, b)
	}
	p.token = issued.Token

	// Who am I. The voice settings are loaded beside the start.
	var who struct {
		Contract  int
		Features  []string
		Operators []struct{ ID string }
	}
	eventually(t, "the voice feature", func() bool {
		p.get(http.StatusOK, &who, http.MethodGet, "/app", nil)
		return slices.Contains(who.Features, "voice")
	})
	for _, f := range []string{"messages", "files", "groups", "voice", "progress", "other_channels", "inner", "topics"} {
		if !slices.Contains(who.Features, f) {
			t.Errorf("features %v lack %s", who.Features, f)
		}
	}
	if who.Contract != 1 || len(who.Operators) != 1 || who.Operators[0].ID != "me" {
		t.Fatalf("GET /app: %+v", who)
	}
	var snap struct{ Cursor string }
	p.get(http.StatusOK, &snap, http.MethodGet, "/app/me/snapshot", nil)
	p.cursor = snap.Cursor
	p.open()

	// Upload 5 MiB and send it; a repeat of the send gets the same answer.
	data := randomBytes(5 << 20)
	file := p.upload(`{"kind":"document","name":"data.bin"}`, data)
	send := p.message(map[string]any{"text": pathFile, "file": file})
	first := p.get(http.StatusCreated, nil, http.MethodPost, "/app/me/messages", send)
	if again := p.get(http.StatusOK, nil, http.MethodPost, "/app/me/messages", send); !bytes.Equal(again, first) {
		t.Errorf("the repeat got %s, the first send %s", again, first)
	}
	var sent struct{ ID int64 }
	if err := json.Unmarshal(first, &sent); err != nil {
		t.Fatal(err)
	}

	// Progress while the Front thinks, then the answer, which ends it.
	thinking := p.progress("thinking")
	if !thinking.Holds || thinking.Message != sent.ID {
		t.Errorf("progress %+v, of row %d", thinking, sent.ID)
	}
	frontHold.open()
	if r := p.rows("the answer and the message as done", says("Kept."), done(sent.ID))[0]; r.Progress != thinking.ID || r.ReplyTo != sent.ID {
		t.Errorf("answer %+v, of progress %s and row %d", r, thinking.ID, sent.ID)
	}

	// Cut the stream, and send what starts a job meanwhile. From the cursor
	// comes what was missed, and nothing that was seen.
	p.closeStream()
	job := p.send(map[string]any{"text": pathJob})
	var seen []pathEvent
	seen = append(seen, p.open()...)
	if !slices.ContainsFunc(seen, func(e pathEvent) bool {
		return e.name == "message" && decodeAs[pathRow](t, e).ID == job
	}) {
		t.Error("the message sent while the stream was cut is missing before ready")
	}
	answered := func(e pathEvent) bool {
		return e.name == "message" && says("On it.")(decodeAs[pathRow](t, e))
	}
	if !slices.ContainsFunc(seen, answered) {
		seen = append(seen, p.until("the job's first answer", answered))
	}
	for _, e := range seen {
		if e.name == "message" && decodeAs[pathRow](t, e).ID < job {
			t.Errorf("seen before the cut, and again: %s", e.Data)
		}
	}

	// The job's progress, then its question, in the app alone.
	working := p.progress("working")
	if working.Holds {
		t.Error("a job's progress holds")
	}
	brainHold.open()
	question := p.row("the question", says(pathQuestion))
	if question.ReplyTo != job || question.Progress != working.ID {
		t.Errorf("question %+v, of row %d and progress %s", question, job, working.ID)
	}

	// A voice message: its transcript, and an answer by voice.
	opus, err := oggopus.Encode(pathTone())
	if err != nil {
		t.Fatal(err)
	}
	spoken := p.send(map[string]any{"file": p.upload(`{"kind":"voice","name":"voice.ogg","duration":1}`, opus)})
	// The audio is made beside the turn: the answer and the message's end come
	// in either order.
	reply := p.rows("the transcript, the answer by voice and the message as done", says(pathSpoken), done(spoken), func(r pathRow) bool {
		return r.ID == spoken && r.Transcript != nil && r.Transcript.State == "done" && r.Text == pathHeard
	})[0]
	if reply.ReplyTo != spoken || reply.File == nil || reply.File.Kind != "voice" {
		t.Errorf("answer by voice %+v", reply)
	}

	// Stop wisp and start it again. The cursor still holds.
	p.closeStream()
	p.stop()
	p.serve()
	for _, e := range p.open() {
		if e.name == "message" && decodeAs[pathRow](t, e).ID < reply.ID {
			t.Errorf("seen before the restart, and again: %s", e.Data)
		}
	}

	// Answer the question in the app: the job goes on, and tells the app alone.
	yes := p.send(map[string]any{"text": pathYes, "reply_to": question.ID})
	told := p.rows("what the job did and the message as done", says(pathDone), done(yes))[0]
	if told.ReplyTo != yes {
		t.Errorf("the job's answer %+v, want it to answer row %d", told, yes)
	}
	if got := telegram.sent(); len(got) != 0 {
		t.Errorf("Telegram got %q", got)
	}

	// What is said in the web chat shows up too.
	p.get(http.StatusOK, nil, http.MethodPost, "/chat/me/messages", fmt.Appendf(nil, `{"text":%q}`, pathWeb))
	p.rows("the web chat's message and its answer",
		func(r pathRow) bool { return r.From == "operator" && r.Via == "web" && r.Text == pathWeb },
		func(r pathRow) bool { return r.From == "assistant" && r.Via == "web" && r.Text == "Hello." })

	// The brain's work, from the first request that asks for it on.
	p.closeStream()
	p.get(http.StatusOK, nil, http.MethodGet, "/app/me/chats/1/messages?limit=1&inner=true", nil)
	p.inner = true
	p.open()
	clock := p.send(map[string]any{"text": pathClock})
	var inner []string
	var call, last int64
	isDone := false
	p.until("the job's rows, its answer and the message as done", func(e pathEvent) bool {
		if e.name != "message" {
			return false
		}
		r := decodeAs[pathRow](t, e)
		switch {
		case done(clock)(r):
			isDone = true
		case r.Kind == "message" && says(pathTime)(r):
			last = r.ID
		case r.Kind == "tool_call":
			call = r.ID
			fallthrough
		// The job can be over before the Front has passed its news on.
		case r.Kind != "message" && r.Kind != "session_end" && last == 0 && !slices.Contains(inner, r.Kind):
			inner = append(inner, r.Kind)
		}
		return isDone && last != 0
	})
	if want := []string{"task", "session_start", "tool_call", "brain_reply"}; !slices.Equal(inner, want) {
		t.Errorf("rows before the answer %q, want %q", inner, want)
	}
	var details struct{ Output string }
	if p.get(http.StatusOK, &details, http.MethodGet, fmt.Sprintf("/app/me/tools/%d", call), nil); details.Output != "12:00" {
		t.Errorf("the call's output %q", details.Output)
	}

	// Read state. Rows of another channel are never unread.
	var read pathRead
	p.get(http.StatusOK, &read, http.MethodPost, "/app/me/chats/1/read", fmt.Appendf(nil, `{"up_to":%d}`, last))
	if read.ReadUpTo != last || read.TakenUpTo != clock || read.Unread != 0 {
		t.Errorf("read state %+v, want read %d and taken %d", read, last, clock)
	}
	p.until("the read event", func(e pathEvent) bool {
		return e.name == "read" && decodeAs[pathRead](t, e).ReadUpTo == last
	})

	// History, two rows at a time, to the beginning.
	var all []pathRow
	for before := ""; ; {
		var page struct {
			Messages []pathRow
			HasMore  bool `json:"has_more"`
		}
		p.get(http.StatusOK, &page, http.MethodGet, "/app/me/chats/1/messages?limit=2"+before, nil)
		all = append(page.Messages, all...)
		if !page.HasMore {
			break
		}
		before = fmt.Sprintf("&before=%d", page.Messages[0].ID)
	}
	var texts []string
	for _, r := range all {
		texts = append(texts, r.Text)
	}
	want := []string{pathFile, "Kept.", pathJob, "On it.", pathQuestion, pathHeard, pathSpoken, pathYes, pathDone, pathWeb, "Hello.", pathClock, "On it.", pathTime}
	if !slices.Equal(texts, want) {
		t.Errorf("history %q, want %q", texts, want)
	}
	if !slices.IsSortedFunc(all, func(a, b pathRow) int { return int(a.ID - b.ID) }) {
		t.Errorf("history out of order: %+v", all)
	}

	// Download, whole and a range.
	if got := p.get(http.StatusOK, nil, http.MethodGet, "/app/me/files/"+file, nil); !bytes.Equal(got, data) {
		t.Errorf("downloaded %d bytes that aren't the %d sent", len(got), len(data))
	}
	if got := p.get(http.StatusPartialContent, nil, http.MethodGet, "/app/me/files/"+file, nil, "Range", "bytes=100-199"); !bytes.Equal(got, data[100:200]) {
		t.Errorf("the range is %d bytes", len(got))
	}

	// Revoke the token in the console: the open stream ends.
	if code, b := ask(http.MethodDelete, "/tokens/"+issued.ID, ""); code/100 != 2 {
		t.Fatalf("revoke: %d %s", code, b)
	}
	if e := p.until("the end of the stream", func(e pathEvent) bool { return e.name == "end" }); e.Reason != "unauthenticated" {
		t.Errorf("the stream ended with %q", e.Reason)
	}
	var problem struct{ Code string }
	p.get(http.StatusUnauthorized, &problem, http.MethodGet, "/app", nil)
	if problem.Code != "unauthenticated" {
		t.Errorf("code %q", problem.Code)
	}
}

func randomBytes(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return b
}

// seedPath stores a setup with a brain and the test's speech provider.
func seedPath(t *testing.T, path string) {
	t.Helper()
	conn, err := openDB(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	d := setup.Default()
	d.Operators = []persona.Operator{{ID: "me", Name: "Sam Example"}}
	d.Brain.Image = "brain:test"
	d.Voice = voice.Settings{
		TTS: voice.TTS{Provider: "apppath", Key: "${APPPATH_KEY}", Voice: "v", LineModel: "l"},
		STT: voice.STT{Provider: "apppath", Key: "${APPPATH_KEY}", Model: "m"},
	}
	if _, err := setup.Seed(t.Context(), setup.NewStores(conn), d, "test"); err != nil {
		t.Fatal(err)
	}
}
