package api_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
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
		sc.Buffer(nil, 1<<20) // a terminal's output is one line of up to 90 kB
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

// openAll opens as many streams as an operator has places, oldest first.
func openAll(c *client, path string) []*stream {
	c.t.Helper()
	open := make([]*stream, 16)
	for i := range open {
		open[i] = c.events(path)
		open[i].untilReady()
	}
	return open
}

// A stream beyond the last place ends the oldest, and only that one.
func TestAppStreamLimit(t *testing.T) {
	t.Parallel()
	c, l, deps := appStreamServer(t, 0, 0, 0)
	open := openAll(c, "/app/me/events?cursor=0-0")
	// A refused request ends none.
	if st, _, body := c.do("GET", "/app/me/events?cursor=nonsense", nil); st != http.StatusGone {
		t.Errorf("17th with a bad cursor: %d %v", st, body)
	}
	var newer []*stream
	for _, oldest := range open[:2] {
		s := c.events("/app/me/events?cursor=0-0")
		s.untilReady()
		newer = append(newer, s)
		oldest.end("replaced")
	}
	// A stream that is left frees its place: the next one ends nothing. It is
	// not the oldest, which would lose its place in any case.
	open[9].close()
	// The server notices a moment later.
	for deadline := time.Now().Add(20 * time.Second); api.AppStreams(deps, "me") != 15; {
		if time.Now().After(deadline) {
			t.Fatalf("%d places taken after one stream was left", api.AppStreams(deps, "me"))
		}
		time.Sleep(10 * time.Millisecond)
	}
	last := c.events("/app/me/events?cursor=0-0")
	last.untilReady()
	appAnswer(t, l, "me", "Yes.")
	for i, s := range slices.Concat(open[2:9], open[10:], newer, []*stream{last}) {
		if f := s.next(); f.event != "message" {
			t.Errorf("stream %d: %+v", i, f)
		}
	}
}

// A stream takes the place of its own credential's oldest, and only without
// one of the operator's oldest.
func TestAppStreamLimitByCredential(t *testing.T) {
	t.Parallel()
	c, l, _ := appStreamServer(t, 0, 0, 0)
	_, tablet := operatorAccount(t, c, "olive", "", nil)
	_, third := operatorAccount(t, c, "remy", "", nil)
	const path = "/app/me/events?cursor=0-0"
	held := tablet.events(path)
	held.untilReady()
	var phone []*stream
	for range 16 {
		s := c.events(path)
		s.untilReady()
		phone = append(phone, s)
	}
	// The phone's own oldest went, not the tablet's, which is older.
	phone[0].end("replaced")
	appAnswer(t, l, "me", "Yes.")
	for i, s := range append([]*stream{held}, phone[1:]...) {
		if f := s.next(); f.event != "message" {
			t.Errorf("stream %d: %+v", i, f)
		}
		s.next() // the answer's read event
	}
	// A credential without a stream takes the oldest of all.
	third.events(path).untilReady()
	held.end("replaced")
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

// A HEAD request gets no stream, and takes no place from one.
func TestAppStreamHead(t *testing.T) {
	t.Parallel()
	c, l, _ := appStreamServer(t, 0, 0, 0)
	open := openAll(c, "/app/me/events?cursor=0-0")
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
	appAnswer(t, l, "me", "Yes.")
	for i, s := range open {
		if f := s.next(); f.event != "message" {
			t.Errorf("stream %d: %+v", i, f)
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

// deleteOnce deletes the account the first time it runs.
func deleteOnce(t *testing.T, c *client, account string) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			if _, err := c.db.Write().ExecContext(context.Background(), `DELETE FROM accounts WHERE id = ?`, account); err != nil {
				t.Error(err)
			}
		})
	}
}

// An account deleted during a check, after its credential held, ends the
// stream as a deleted account, not as one that lost the operator.
func TestAppStreamAccountDeletedDuringACheck(t *testing.T) {
	t.Parallel()
	c, _, deps := appStreamServer(t, 20*time.Millisecond, 0, 0)
	account, phone := operatorAccount(t, c, "olive", "", nil)
	api.SetAppStreamRechecked(deps, deleteOnce(t, c, account))
	s := phone.events("/app/me/events?cursor=0-0")
	s.end("unauthenticated")
}

// An account deleted right after a check refused, for its permission or for an
// operator that left the setup, ends the stream as a deleted account too.
func TestAppStreamAccountDeletedAfterARefusal(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name   string
		refuse func(deps *api.Deps, f func())
		take   func(ctx context.Context, c *client, account string) error
	}{
		{"the permission", func(deps *api.Deps, f func()) { api.SetAppStreamHooks(deps, f, nil) },
			func(ctx context.Context, c *client, account string) error {
				// No role that the console has: SetAccess would refuse it.
				if _, err := c.db.Write().ExecContext(ctx, `UPDATE accounts SET role = 'none' WHERE id = ?`, account); err != nil {
					return err
				}
				return c.sign.Grants(ctx)
			}},
		{"the operator in the setup", api.SetAppStreamRechecked,
			func(ctx context.Context, c *client, _ string) error {
				_, err := c.db.Write().ExecContext(ctx,
					`UPDATE resources SET id = 'sam', doc = json_set(doc, '$.id', 'sam') WHERE kind = ? AND id = 'me'`, setup.KindOperator)
				return err
			}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c, _, deps := appStreamServer(t, 20*time.Millisecond, 0, 0)
			account, phone := operatorAccount(t, c, "olive", "", nil)
			var once sync.Once
			tt.refuse(deps, func() {
				once.Do(func() {
					if err := tt.take(context.Background(), c, account); err != nil {
						t.Error(err)
					}
				})
			})
			api.SetAppStreamRefused(deps, deleteOnce(t, c, account))
			phone.events("/app/me/events?cursor=0-0").end("unauthenticated")
		})
	}
}

// An account deleted after its request was authenticated answers as a deleted
// account, not as one without the operator.
func TestAppAccountDeletedDuringARequest(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"/app", "/app/me/events?cursor=0-0"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			c, _, deps := appStreamServer(t, 0, 0, 0)
			account, phone := operatorAccount(t, c, "olive", "", nil)
			api.SetAccessHook(deps, deleteOnce(t, c, account))
			st, _, body := phone.do("GET", path, nil)
			if st != http.StatusUnauthorized || body["code"] != "unauthenticated" {
				t.Errorf("got %d %v", st, body)
			}
		})
	}
}

// A refusal stands when the second look at the credential fails for another
// reason: the stream ends either way.
func TestAppStreamRefusalStandsWhenTheCredentialCannotBeChecked(t *testing.T) {
	t.Parallel()
	c, _, deps := appStreamServer(t, 20*time.Millisecond, 0, 0)
	account, phone := operatorAccount(t, c, "olive", "", nil)
	var once sync.Once
	api.SetAppStreamRechecked(deps, func() {
		once.Do(func() {
			if err := c.sign.Accounts.SetAccess(context.Background(), account, "operator", nil); err != nil {
				t.Error(err)
			}
			if _, err := c.db.Write().ExecContext(context.Background(), `ALTER TABLE auth_api_tokens RENAME TO auth_api_tokens_gone`); err != nil {
				t.Error(err)
			}
		})
	})
	s := phone.events("/app/me/events?cursor=0-0")
	s.end("forbidden")
}

// An account that is there but sees no operator is answered as before, also
// when it can't be told whether it is there.
func TestAppAccountWithoutOperators(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		hook func(t *testing.T, c *client) func()
	}{
		{"there", func(*testing.T, *client) func() { return nil }},
		{"lookup fails", func(t *testing.T, c *client) func() {
			var once sync.Once
			return func() {
				once.Do(func() {
					if _, err := c.db.Write().ExecContext(context.Background(),
						`ALTER TABLE accounts RENAME COLUMN display_name TO display_name_gone`); err != nil {
						t.Error(err)
					}
				})
			}
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c, _, deps := appStreamServer(t, 0, 0, 0)
			account, phone := operatorAccount(t, c, "olive", "", nil)
			if err := c.sign.Accounts.SetAccess(t.Context(), account, "operator", nil); err != nil {
				t.Fatal(err)
			}
			api.SetAccessHook(deps, tt.hook(t, c))
			st, _, body := phone.do("GET", "/app/me/events?cursor=0-0", nil)
			if st != http.StatusNotFound || body["code"] != "not_found" {
				t.Errorf("got %d %v", st, body)
			}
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

// smallBuffers gives each connection a small send buffer, so that a client
// that stops reading soon blocks the server's writes.
type smallBuffers struct{ net.Listener }

func (l smallBuffers) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if tcp, ok := c.(*net.TCPConn); ok {
		err = tcp.SetWriteBuffer(4096)
	}
	return c, err
}

// serveStreams runs the API as serve does, so that a stop drains it.
func serveStreams(t *testing.T, deps *api.Deps) (addr string, stop context.CancelFunc, done <-chan error) {
	t.Helper()
	h, _ := api.Handler(deps)
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var g httpserver.Group
	g.AddListener("test", httpserver.New(h, httpserver.Config{}), smallBuffers{ln})
	ctx, stop := context.WithCancel(t.Context())
	t.Cleanup(stop)
	ran := make(chan error, 1)
	go func() { ran <- g.Run(ctx) }()
	return ln.Addr().String(), stop, ran
}

// stalledStream opens a stream over a log far larger than the buffers, reads
// its status line and then nothing, and returns once the server's writes block.
func stalledStream(t *testing.T, c *client, l *applog.Log, addr string) (net.Conn, *bufio.Reader) {
	t.Helper()
	for range 100 {
		appAnswer(t, l, "me", strings.Repeat("long ", 3000))
	}
	conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := conn.(*net.TCPConn).SetReadBuffer(4096); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(conn, "GET "+api.Prefix+"/app/me/events?cursor=0-0 HTTP/1.1\r\nHost: example.com\r\n"+
		"Authorization: Bearer "+c.token+"\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	if err := conn.SetReadDeadline(time.Now().Add(20 * time.Second)); err != nil {
		t.Fatal(err)
	}
	r := bufio.NewReader(conn)
	if line, err := r.ReadString('\n'); err != nil || !strings.Contains(line, " 200 ") {
		t.Fatalf("status: %q %v", line, err)
	}
	time.Sleep(500 * time.Millisecond)
	return conn, r
}

// A stalled stream that is replaced doesn't stay blocked in its write.
func TestAppStreamReplacesAStalledOne(t *testing.T) {
	t.Parallel()
	c, l, deps := appStreamServer(t, 0, 0, 0)
	addr, _, _ := serveStreams(t, deps)
	conn, r := stalledStream(t, c, l, addr)
	st, _, snapshot := c.do("GET", "/app/me/snapshot", nil)
	cursor, _ := snapshot["cursor"].(string)
	if st != http.StatusOK || cursor == "" {
		t.Fatalf("snapshot: %d %v", st, snapshot)
	}
	for range 16 {
		openStream(t, http.DefaultClient, "http://"+addr+api.Prefix+"/app/me/events?cursor="+cursor,
			"Authorization", "Bearer "+c.token).untilReady()
	}
	// The blocked write is given up; only then does the client read again.
	time.Sleep(3 * time.Second)
	if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(r)
	var timeout net.Error
	if errors.As(err, &timeout) && timeout.Timeout() {
		t.Fatalf("the replaced stream is still open after %d bytes", len(got))
	}
	if n := strings.Count(string(got), "event: message"); n >= 100 {
		t.Errorf("%d messages: the write never blocked", n)
	}
}

func TestAppStreamEndsWithTheServer(t *testing.T) {
	t.Parallel()
	c, l, deps := appStreamServer(t, 0, 0, 0)
	appAnswer(t, l, "me", "Yes.")
	addr, stop, done := serveStreams(t, deps)
	s := openStream(t, http.DefaultClient, "http://"+addr+api.Prefix+"/app/me/events?cursor=0-0",
		"Authorization", "Bearer "+c.token)
	s.untilReady()
	stop()
	s.end("closing")
	if err := <-done; err != nil {
		t.Error(err)
	}
}

// A stalled client doesn't hold up the server's stop.
func TestAppStreamStopsWithAStalledClient(t *testing.T) {
	t.Parallel()
	c, l, deps := appStreamServer(t, 0, 0, 0)
	addr, stop, done := serveStreams(t, deps)
	stalledStream(t, c, l, addr)
	start := time.Now()
	stop()
	err := <-done
	if took := time.Since(start); took > 8*time.Second {
		t.Errorf("the stop took %v: %v", took, err)
	}
}

// A stop ends a stream before its next event, not after the page being sent:
// the write limit of the stop already runs, and a slow client could miss end.
func TestAppStreamStopsBetweenEvents(t *testing.T) {
	t.Parallel()
	c, l, deps := appStreamServer(t, 0, 0, 0)
	appAnswer(t, l, "me", "Yes.")
	addr, stop, done := serveStreams(t, deps)
	// The server stops after the page is read and before it is sent. Its
	// listener closes only after its streams are told to end.
	api.SetAppStreamHooks(deps, nil, func() {
		stop()
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			conn, err := net.Dial("tcp", addr)
			if err != nil {
				return
			}
			_ = conn.Close()
		}
		t.Error("the server still listens")
	})
	s := openStream(t, http.DefaultClient, "http://"+addr+api.Prefix+"/app/me/events?cursor=0-0",
		"Authorization", "Bearer "+c.token)
	if f := s.next(); f.event != "end" || f.data != `{"reason":"closing"}` {
		t.Errorf("first: %+v, want end closing", f)
	}
	if err := <-done; err != nil {
		t.Error(err)
	}
}

// The checks start on a fixed beat, however long each takes.
func TestAppStreamChecksOnABeat(t *testing.T) {
	t.Parallel()
	const every, slow = 400 * time.Millisecond, 300 * time.Millisecond
	c, _, deps := appStreamServer(t, every, 0, 0)
	started := make(chan time.Time, 100)
	api.SetAppStreamHooks(deps, func() {
		started <- time.Now()
		time.Sleep(slow)
	}, nil)
	c.events("/app/me/events?cursor=0-0").untilReady()
	var first, last time.Time
	for i := range 5 {
		select {
		case last = <-started:
		case <-time.After(20 * time.Second):
			t.Fatalf("%d checks", i)
		}
		if i == 0 {
			first = last
		}
	}
	// Four beats; counted from each check's end they would take 2.8 s.
	if took := last.Sub(first); took > 4*every+2*slow {
		t.Errorf("5 checks started over %v", took)
	}
}

// What is stored after a read and before the stream looks for changes is not
// missed, and ready follows it.
func TestAppStreamChangeDuringARead(t *testing.T) {
	t.Parallel()
	c, l, deps := appStreamServer(t, 0, 0, time.Hour)
	var during atomic.Pointer[string]
	api.SetAppStreamHooks(deps, nil, func() {
		if text := during.Swap(nil); text != nil {
			appAnswer(t, l, "me", *text)
		}
	})
	text := func(f frame) string {
		data, _ := f.envelope(t)["data"].(map[string]any)
		s, _ := data["text"].(string)
		return s
	}

	during.Store(new("first"))
	s := c.events("/app/me/events?cursor=0-0")
	before, _ := s.untilReady()
	if !slices.ContainsFunc(before, func(f frame) bool { return text(f) == "first" }) {
		t.Fatalf("before ready: %v", ids(before))
	}
	// The same for a read of an open stream.
	during.Store(new("third"))
	appAnswer(t, l, "me", "second")
	for _, want := range []string{"second", "third"} {
		f := s.next()
		for f.event != "message" {
			f = s.next()
		}
		if got := text(f); got != want {
			t.Fatalf("%q, want %q", got, want)
		}
	}
}
