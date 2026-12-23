package api_test

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/cookiejar"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/rbac"
	"github.com/aurimasniekis/go-x/httpserver"

	"github.com/aurimasniekis/go-wisp/internal/api"
	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/setup"
)

// appStreamServer is a server with its app log and shortened stream times; a
// zero time keeps the usual one.
func appStreamServer(t *testing.T, check, ping, reread time.Duration) (*client, *applog.Log, *api.Deps) {
	t.Helper()
	var deps *api.Deps
	c := newServerWith(t, func(d *api.Deps) {
		api.SetAppStreamTimes(d, check, ping, reread)
		deps = d
	})
	return c, deps.AppLog, deps
}

// frame is one server-sent event, or a comment line.
type frame struct {
	event, id, data, comment string
}

func (f frame) envelope(t *testing.T) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(f.data), &m); err != nil {
		t.Fatalf("data %q: %v", f.data, err)
	}
	return m
}

type stream struct {
	t      *testing.T
	res    *http.Response
	frames chan frame
	close  context.CancelFunc
}

// openStream asks for the event stream. The request and every read end after
// 30 s at the latest, so that a stream that says nothing fails the test.
func openStream(t *testing.T, hc *http.Client, url string, header ...string) *stream {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	res, err := hc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = res.Body.Close() })
	s := &stream{t: t, res: res, frames: make(chan frame, 1000), close: cancel}
	if res.StatusCode != http.StatusOK {
		return s
	}
	go func() {
		defer close(s.frames)
		sc := bufio.NewScanner(res.Body)
		var f frame
		for sc.Scan() {
			line := sc.Text()
			key, value, _ := strings.Cut(line, ": ")
			switch {
			case line == "":
				s.frames <- f
				f = frame{}
			case strings.HasPrefix(line, ":"):
				f.comment = value
			case key == "event":
				f.event = value
			case key == "id":
				f.id = value
			case key == "data":
				f.data = value
			}
		}
	}()
	return s
}

func (c *client) events(path string, header ...string) *stream {
	c.t.Helper()
	return openStream(c.t, http.DefaultClient, c.srv.URL+api.Prefix+path,
		append([]string{"Authorization", "Bearer " + c.token}, header...)...)
}

// next returns the next frame that isn't a comment.
func (s *stream) next() frame {
	s.t.Helper()
	for {
		f, ok := <-s.frames
		if !ok {
			s.t.Fatalf("the stream ended or said nothing (status %d)", s.res.StatusCode)
		}
		if f.comment == "" {
			return f
		}
	}
}

// untilReady returns the events up to ready, and ready itself.
func (s *stream) untilReady() ([]frame, frame) {
	s.t.Helper()
	var out []frame
	for {
		f := s.next()
		if f.event == "ready" {
			return out, f
		}
		out = append(out, f)
	}
}

// end reads an end event and the end of the stream.
func (s *stream) end(reason string) {
	s.t.Helper()
	f := s.next()
	for f.event != "end" {
		f = s.next()
	}
	if want := `{"reason":"` + reason + `"}`; f.data != want || f.id != "" {
		s.t.Errorf("end: %+v, want %s", f, want)
	}
	for f := range s.frames {
		s.t.Errorf("after end: %+v", f)
	}
}

func ids(frames []frame) []string {
	out := []string{}
	for _, f := range frames {
		out = append(out, f.event+" "+f.id)
	}
	return out
}

func TestAppStreamResume(t *testing.T) {
	t.Parallel()
	c, l, _ := appStreamServer(t, 0, 0, 0)
	appSend(t, l, "me", 1, "Is the backup done?")
	appAnswer(t, l, "me", "Yes.")
	if _, err := l.MarkRead(t.Context(), "me", applog.QuickChat, 2); err != nil {
		t.Fatal(err)
	}
	appAnswer(t, l, "me", "An hour ago.")

	s := c.events("/app/me/events?cursor=0-0")
	if ct := s.res.Header.Get("Content-Type"); s.res.StatusCode != http.StatusOK || ct != "text/event-stream" {
		t.Fatalf("%d %s", s.res.StatusCode, ct)
	}
	all, ready := s.untilReady()
	if len(all) < 4 {
		t.Fatalf("events: %v", ids(all))
	}
	for _, f := range all {
		e := f.envelope(t)
		at, _ := e["at"].(string)
		data, _ := e["data"].(map[string]any)
		if e["cursor"] != f.id || e["type"] != f.event || !appTimePattern.MatchString(at) || data == nil {
			t.Errorf("envelope: %+v", f)
		}
		switch f.event {
		case "message":
			if data["id"] == nil || data["rev"] == nil {
				t.Errorf("row: %v", data)
			}
		case "read":
			if data["read_up_to"] != float64(2) || data["unread"] == nil {
				t.Errorf("read: %v", data)
			}
		default:
			t.Errorf("event %q", f.event)
		}
	}
	e := ready.envelope(t)
	progress, ok := e["data"].(map[string]any)["progress"].([]any)
	if ready.id != "" || e["type"] != "ready" || e["cursor"] != all[len(all)-1].id || !ok || len(progress) != 0 {
		t.Errorf("ready: %+v", ready)
	}

	// From every event on, the rest is what follows it, once each.
	for i, f := range all {
		rest, again := c.events("/app/me/events?cursor=" + f.id).untilReady()
		if !slices.Equal(ids(rest), ids(all[i+1:])) {
			t.Errorf("after %s: %v, want %v", f.id, ids(rest), ids(all[i+1:]))
		}
		if i == len(all)-1 && again.envelope(t)["cursor"] != f.id {
			t.Errorf("ready: %+v", again)
		}
	}
	// Last-Event-ID counts when the query has no cursor, or an empty one.
	for _, path := range []string{"/app/me/events", "/app/me/events?cursor="} {
		rest, _ := c.events(path, "Last-Event-ID", all[1].id).untilReady()
		if !slices.Equal(ids(rest), ids(all[2:])) {
			t.Errorf("%s: %v", path, ids(rest))
		}
	}
	rest, _ := c.events("/app/me/events?cursor="+all[2].id, "Last-Event-ID", all[0].id).untilReady()
	if !slices.Equal(ids(rest), ids(all[3:])) {
		t.Errorf("query and header: %v", ids(rest))
	}

	// The open stream goes on, and ready doesn't come again.
	appAnswer(t, l, "me", "At six.")
	live := s.next()
	if live.event != "message" || live.envelope(t)["data"].(map[string]any)["text"] != "At six." {
		t.Errorf("live: %+v", live)
	}
	counted := s.next()
	rest, _ = c.events("/app/me/events?cursor=" + all[len(all)-1].id).untilReady()
	if !slices.Equal(ids(rest), ids([]frame{live, counted})) {
		t.Errorf("after the break: %v", ids(rest))
	}
}

// Events beyond one read come in order, and ready follows the last of them.
func TestAppStreamMany(t *testing.T) {
	t.Parallel()
	c, l, _ := appStreamServer(t, 0, 0, 0)
	const n = 250
	for range n {
		appAnswer(t, l, "me", "Again.")
	}
	got, _ := c.events("/app/me/events?cursor=0-0").untilReady()
	// Each answer also changes the unread count, with a read event.
	got = slices.DeleteFunc(got, func(f frame) bool { return f.event != "message" })
	if len(got) != n {
		t.Fatalf("%d rows, want %d", len(got), n)
	}
	for i, f := range got {
		if id := f.envelope(t)["data"].(map[string]any)["id"]; id != float64(i+1) {
			t.Fatalf("event %d is row %v", i, id)
		}
	}
}

// A change whose wake-up was lost is found by reading again.
func TestAppStreamRereads(t *testing.T) {
	t.Parallel()
	c, l, _ := appStreamServer(t, 0, 0, 20*time.Millisecond)
	appAnswer(t, l, "me", "Yes.")
	s := c.events("/app/me/events?cursor=0-0")
	s.untilReady()
	// An event stored behind the log's back wakes nobody.
	if _, err := c.db.Write().ExecContext(t.Context(),
		`INSERT INTO app_events (operator, nonce, at, type, ref) VALUES ('me', 'aaaaaaaa', 0, 'removed', 1)`); err != nil {
		t.Fatal(err)
	}
	f := s.next()
	if f.event != "removed" || f.envelope(t)["data"].(map[string]any)["up_to"] != float64(1) {
		t.Errorf("%+v", f)
	}
}

// pruneEvents drops the events up to the cursor's, as retention does.
func pruneEvents(t *testing.T, c *client, cursor string) {
	t.Helper()
	seq, _, _ := strings.Cut(cursor, "-")
	for _, q := range []string{
		`DELETE FROM app_events WHERE operator = 'me' AND seq <= ?`,
		`UPDATE app_operators SET pruned_to = ? WHERE operator = 'me'`,
	} {
		if _, err := c.db.Write().ExecContext(t.Context(), q, seq); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAppStreamRefuses(t *testing.T) {
	t.Parallel()
	c, l, _ := appStreamServer(t, 0, 0, 0)
	for range 3 {
		appAnswer(t, l, "me", "Yes.")
	}
	all, _ := c.events("/app/me/events?cursor=0-0").untilReady()
	number, _, _ := strings.Cut(all[0].id, "-")
	pruneEvents(t, c, all[1].id)

	for _, tt := range []struct {
		name, query string
		status      int
		code        string
	}{
		{"no cursor", "", 422, "validation_failed"},
		{"an empty one", "?cursor=", 422, "validation_failed"},
		{"malformed", "?cursor=nonsense", 410, "cursor_unknown"},
		// A pruned number doesn't make a malformed cursor an expired one.
		{"a pruned number alone", "?cursor=" + number, 410, "cursor_unknown"},
		{"a pruned number and junk", "?cursor=" + number + "-x", 410, "cursor_unknown"},
		{"over 64 characters", "?cursor=" + strings.Repeat("1", 65), 410, "cursor_unknown"},
		{"never given", "?cursor=999999-aaaaaaaa", 410, "cursor_unknown"},
		{"pruned", "?cursor=" + all[0].id, 410, "cursor_expired"},
		{"the start of a pruned log", "?cursor=0-0", 410, "cursor_expired"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			st, _, body := c.do("GET", "/app/me/events"+tt.query, nil)
			if st != tt.status || body["code"] != tt.code {
				t.Errorf("%d %v, want %d %s", st, body, tt.status, tt.code)
			}
		})
	}
}

// The events after an open stream's position can be pruned: the app
// reconnects, and then learns that its cursor expired.
func TestAppStreamExpiresWhileOpen(t *testing.T) {
	t.Parallel()
	c, l, _ := appStreamServer(t, 0, 0, 20*time.Millisecond)
	appAnswer(t, l, "me", "Yes.")
	s := c.events("/app/me/events?cursor=0-0")
	got, _ := s.untilReady()
	appAnswer(t, l, "me", "No.")
	s.next()
	f := s.next() // the answer's read event, where the stream now is
	pruneEvents(t, c, f.id)
	s.end("error")
	for _, cursor := range []string{got[0].id, f.id} {
		if st, _, body := c.do("GET", "/app/me/events?cursor="+cursor, nil); st != http.StatusGone || body["code"] != "cursor_expired" {
			t.Errorf("%s: %d %v", cursor, st, body)
		}
	}
}

func TestAppStreamLimit(t *testing.T) {
	t.Parallel()
	c, _, _ := appStreamServer(t, 0, 0, 0)
	var open []*stream
	for range 16 {
		s := c.events("/app/me/events?cursor=0-0")
		s.untilReady()
		open = append(open, s)
	}
	s := c.events("/app/me/events?cursor=0-0")
	var body map[string]any
	_ = json.NewDecoder(s.res.Body).Decode(&body)
	if s.res.StatusCode != http.StatusTooManyRequests || body["code"] != "rate_limited" || s.res.Header.Get("Retry-After") != "30" {
		t.Errorf("17th: %d %v Retry-After %q", s.res.StatusCode, body, s.res.Header.Get("Retry-After"))
	}
	// A cursor that can't be resumed is answered first.
	if st, _, body := c.do("GET", "/app/me/events?cursor=nonsense", nil); st != http.StatusGone {
		t.Errorf("17th with a bad cursor: %d %v", st, body)
	}
	// A stream that is left gives its place back.
	open[0].close()
	deadline := time.Now().Add(10 * time.Second)
	for {
		s := c.events("/app/me/events?cursor=0-0")
		if s.res.StatusCode == http.StatusOK {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no place after one was left: %d", s.res.StatusCode)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestAppStreamPings(t *testing.T) {
	t.Parallel()
	c, l, _ := appStreamServer(t, 0, 20*time.Millisecond, 0)
	s := c.events("/app/me/events?cursor=0-0")
	s.untilReady()
	comment := func() {
		t.Helper()
		for f := range s.frames {
			if f.comment != "" {
				return
			}
		}
		t.Fatal("no comment line")
	}
	comment()
	// Also between events.
	appAnswer(t, l, "me", "Yes.")
	if f := s.next(); f.event != "message" {
		t.Errorf("%+v", f)
	}
	comment()
}

// A HEAD request gets no stream and takes no place.
func TestAppStreamHead(t *testing.T) {
	t.Parallel()
	c, _, _ := appStreamServer(t, 0, 0, 0)
	for range 20 {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodHead, c.srv.URL+api.Prefix+"/app/me/events?cursor=0-0", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+c.token)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("HEAD: %d", res.StatusCode)
		}
	}
}

// operatorAccount makes an account linked to "me" and a token of its own.
func operatorAccount(t *testing.T, c *client, name, password string, perms []rbac.Permission) (string, *client) {
	t.Helper()
	ctx := t.Context()
	acc, err := c.sign.Accounts.Create(ctx, name, name, password)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.sign.Accounts.SetAccess(ctx, acc.ID, "operator", []string{"me"}); err != nil {
		t.Fatal(err)
	}
	if err := c.sign.Grants(ctx); err != nil {
		t.Fatal(err)
	}
	tok, err := c.sign.IssueToken(ctx, acc.ID, "phone", perms, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return acc.ID, withToken(c, tok)
}

func TestAppStreamScope(t *testing.T) {
	t.Parallel()
	c, _, _ := appStreamServer(t, 0, 0, 0)
	_, phone := operatorAccount(t, c, "olive", "", nil)
	_, reader := operatorAccount(t, c, "remy", "", []rbac.Permission{{Object: "app", Action: "read"}})
	_, without := operatorAccount(t, c, "wren", "", []rbac.Permission{{Object: "system", Action: "read"}})
	for _, op := range []string{"other", "nobody"} {
		if st, _, body := phone.do("GET", "/app/"+op+"/events?cursor=0-0", nil); st != http.StatusNotFound || body["code"] != "not_found" {
			t.Errorf("%s: %d %v, want 404", op, st, body)
		}
	}
	if st, _, body := without.do("GET", "/app/me/events?cursor=0-0", nil); st != http.StatusForbidden || body["code"] != "forbidden" {
		t.Errorf("without the area: %d %v, want 403", st, body)
	}
	for _, who := range []*client{phone, reader} {
		who.events("/app/me/events?cursor=0-0").untilReady()
	}
}

// What ends a request's access ends an open stream.
func TestAppStreamEndsWithTheCredential(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, reason string
		end          func(t *testing.T, c *client, account string)
	}{
		{"token revoked", "unauthenticated", func(t *testing.T, c *client, account string) {
			if err := c.sign.RevokeTokens(t.Context(), account); err != nil {
				t.Fatal(err)
			}
		}},
		{"account deleted", "unauthenticated", func(t *testing.T, c *client, account string) {
			if _, err := c.db.Write().ExecContext(t.Context(), `DELETE FROM accounts WHERE id = ?`, account); err != nil {
				t.Fatal(err)
			}
		}},
		{"operator taken from the account", "forbidden", func(t *testing.T, c *client, account string) {
			if err := c.sign.Accounts.SetAccess(t.Context(), account, "operator", nil); err != nil {
				t.Fatal(err)
			}
		}},
		{"operator removed from the setup", "forbidden", func(t *testing.T, c *client, _ string) {
			if _, err := c.db.Write().ExecContext(t.Context(), `UPDATE resources SET id = 'sam', doc = json_set(doc, '$.id', 'sam') WHERE kind = ? AND id = 'me'`,
				setup.KindOperator); err != nil {
				t.Fatal(err)
			}
		}},
		{"setup unreadable", "error", func(t *testing.T, c *client, _ string) {
			if _, err := c.db.Write().ExecContext(t.Context(), `UPDATE resources SET doc = '{"telegram":5}' WHERE kind = ? AND id = 'me'`,
				setup.KindOperator); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c, _, _ := appStreamServer(t, 20*time.Millisecond, 0, 0)
			account, phone := operatorAccount(t, c, "olive", "", nil)
			s := phone.events("/app/me/events?cursor=0-0")
			s.untilReady()
			tt.end(t, c, account)
			s.end(tt.reason)
		})
	}
}

func TestAppStreamSession(t *testing.T) {
	t.Parallel()
	c, _, _ := appStreamServer(t, 20*time.Millisecond, 0, 0)
	h, err := c.sign.Hasher.Hash(t.Context(), "correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	operatorAccount(t, c, "olive", h, nil)
	jar, _ := cookiejar.New(nil)
	b := &browser{t: t, c: c, http: &http.Client{Jar: jar}}
	if st, me := b.do("POST", "/auth/login", map[string]any{"username": "olive", "password": "correct horse battery"}); st != http.StatusOK {
		t.Fatalf("sign-in: %d %v", st, me)
	}
	s := openStream(t, b.http, c.srv.URL+api.Prefix+"/app/me/events?cursor=0-0")
	s.untilReady()
	// The stream outlasts checks of a session that still holds.
	time.Sleep(100 * time.Millisecond)
	select {
	case f := <-s.frames:
		t.Fatalf("the session still holds: %+v", f)
	default:
	}
	if st, body := b.do("POST", "/auth/logout", map[string]any{}); st >= 300 {
		t.Fatalf("sign-out: %d %v", st, body)
	}
	s.end("unauthenticated")
}

func TestAppStreamEndsWithTheServer(t *testing.T) {
	t.Parallel()
	c, l, deps := appStreamServer(t, 0, 0, 0)
	appAnswer(t, l, "me", "Yes.")
	h, _ := api.Handler(deps)
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var g httpserver.Group
	g.AddListener("test", httpserver.New(h, httpserver.Config{}), ln)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	done := make(chan error, 1)
	go func() { done <- g.Run(ctx) }()
	s := openStream(t, http.DefaultClient, "http://"+ln.Addr().String()+api.Prefix+"/app/me/events?cursor=0-0",
		"Authorization", "Bearer "+c.token)
	s.untilReady()
	stop()
	s.end("closing")
	if err := <-done; err != nil {
		t.Error(err)
	}
}
