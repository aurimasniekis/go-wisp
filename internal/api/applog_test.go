package api_test

import (
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/rbac"

	"github.com/aurimasniekis/go-wisp/internal/api"
	"github.com/aurimasniekis/go-wisp/internal/applog"
)

// appLogServer is a server with its app log, for tests that fill it.
func appLogServer(t *testing.T) (*client, *applog.Log) {
	t.Helper()
	var l *applog.Log
	c := newServerWith(t, func(d *api.Deps) { l = d.AppLog })
	return c, l
}

func appSend(t *testing.T, l *applog.Log, operator string, client int64, text string) {
	t.Helper()
	if _, _, err := l.Accept(t.Context(), operator, applog.Send{ClientID: client, Chat: applog.QuickChat,
		Written: time.Now(), Text: text, Format: "plain"}); err != nil {
		t.Fatal(err)
	}
}

func appAnswer(t *testing.T, l *applog.Log, operator, text string) {
	t.Helper()
	if err := l.Write(t.Context(), operator, func(tx *applog.Tx) error {
		_, err := tx.Insert(applog.Row{Chat: applog.QuickChat, From: applog.FromAssistant, Text: text, Format: "markdown", ReplyTo: 1})
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func rowIDs(rows any) []int {
	out := []int{}
	for _, r := range rows.([]any) {
		out = append(out, int(r.(map[string]any)["id"].(float64)))
	}
	return out
}

func TestAppSnapshotHistoryRead(t *testing.T) {
	t.Parallel()
	c, l := appLogServer(t)

	st, _, snap := c.do("GET", "/app/me/snapshot", nil)
	if st != http.StatusOK || snap["cursor"] != "0-0" || snap["removed_up_to"] != float64(0) {
		t.Fatalf("empty snapshot: %d %v", st, snap)
	}
	chat := snap["chats"].([]any)[0].(map[string]any)
	if msgs, ok := chat["messages"].([]any); !ok || len(msgs) != 0 || chat["kind"] != "quick" || chat["has_more"] != false ||
		chat["read_up_to"] != float64(0) || chat["taken_up_to"] != float64(0) || chat["unread"] != float64(0) {
		t.Errorf("empty chat: %v", chat)
	}
	st, _, page := c.do("GET", "/app/me/chats/1/messages", nil)
	if msgs, ok := page["messages"].([]any); st != http.StatusOK || !ok || len(msgs) != 0 || page["has_more"] != false {
		t.Errorf("empty history: %d %v", st, page)
	}

	appSend(t, l, "me", -4611686018427387904, "Is the backup done?")
	appAnswer(t, l, "me", "Yes.")
	appAnswer(t, l, "me", "An hour ago.")

	_, _, snap = c.do("GET", "/app/me/snapshot?messages=2", nil)
	chat = snap["chats"].([]any)[0].(map[string]any)
	if !slices.Equal(rowIDs(chat["messages"]), []int{2, 3}) || chat["has_more"] != true || chat["unread"] != float64(2) {
		t.Errorf("snapshot: %v", chat)
	}
	cursor, _ := snap["cursor"].(string)
	if p, err := l.After(t.Context(), "me", applog.Cursor(cursor), 10); err != nil || len(p.Events) != 0 {
		t.Errorf("cursor %q: %v %v", cursor, p.Events, err)
	}

	_, _, page = c.do("GET", "/app/me/chats/1/messages?before=2&limit=2", nil)
	if !slices.Equal(rowIDs(page["messages"]), []int{1}) || page["has_more"] != false {
		t.Errorf("history: %v", page)
	}
	row := page["messages"].([]any)[0].(map[string]any)
	if row["rev"] != float64(1) || row["kind"] != "message" || row["chat"] != float64(1) || row["from"] != "operator" ||
		row["client_id"] != "-4611686018427387904" || row["text"] != "Is the backup done?" || row["format"] != "plain" ||
		row["state"] != "queued" {
		t.Errorf("row: %v", row)
	}
	if at, _ := row["at"].(string); !appTimePattern.MatchString(at) {
		t.Errorf("at: %v", row["at"])
	}
	// What a row doesn't have is left out, never null.
	for _, field := range []string{"via", "reply_to", "group", "transcript", "progress", "file"} {
		if v, has := row[field]; has {
			t.Errorf("%s: %v", field, v)
		}
	}

	st, _, read := c.do("POST", "/app/me/chats/1/read", map[string]any{"up_to": 2})
	if st != http.StatusOK || read["chat"] != float64(1) || read["read_up_to"] != float64(2) || read["unread"] != float64(1) ||
		read["taken_up_to"] != float64(0) {
		t.Errorf("read: %d %v", st, read)
	}
	rev := read["rev"]
	st, _, read = c.do("POST", "/app/me/chats/1/read", map[string]any{"up_to": 0})
	if st != http.StatusOK || read["read_up_to"] != float64(2) || read["rev"] != rev {
		t.Errorf("read backwards: %d %v", st, read)
	}
	st, _, read = c.do("POST", "/app/me/chats/1/read", map[string]any{"up_to": 2147483647})
	if st != http.StatusOK || read["read_up_to"] != float64(3) || read["unread"] != float64(0) {
		t.Errorf("read past the end: %d %v", st, read)
	}
}

func TestAppLogRefuses(t *testing.T) {
	t.Parallel()
	c := newServer(t)
	for _, path := range []string{"/app/me/chats/2/messages", "/app/me/chats/0/messages"} {
		if st, _, body := c.do("GET", path, nil); st != http.StatusNotFound || body["code"] != "not_found" {
			t.Errorf("%s: %d %v", path, st, body)
		}
	}
	if st, _, body := c.do("POST", "/app/me/chats/2/read", map[string]any{"up_to": 1}); st != http.StatusNotFound || body["code"] != "not_found" {
		t.Errorf("read of another chat: %d %v", st, body)
	}
	for _, path := range []string{
		"/app/me/snapshot?messages=0", "/app/me/snapshot?messages=201", "/app/me/chats/1/messages?limit=0",
		"/app/me/chats/1/messages?limit=201", "/app/me/chats/1/messages?before=0",
	} {
		if st, _, body := c.do("GET", path, nil); st != http.StatusUnprocessableEntity || body["code"] != "validation_failed" {
			t.Errorf("%s: %d %v", path, st, body)
		}
	}
	for _, tt := range []struct {
		name, contentType, body string
		status                  int
		code                    string
	}{
		{"no body", "application/json", ``, 422, "validation_failed"},
		{"not JSON", "application/json", `{`, 422, "validation_failed"},
		{"not an object", "application/json", `7`, 422, "validation_failed"},
		{"nothing in it", "application/json", `{}`, 422, "validation_failed"},
		{"null", "application/json", `{"up_to":null}`, 422, "validation_failed"},
		{"negative", "application/json", `{"up_to":-1}`, 422, "validation_failed"},
		{"over 32 bits", "application/json", `{"up_to":2147483648}`, 422, "validation_failed"},
		{"a fraction", "application/json", `{"up_to":1.5}`, 422, "validation_failed"},
		{"an unknown field", "application/json", `{"up_to":1,"upto":1}`, 422, "validation_failed"},
		{"another type", "text/plain", `{"up_to":1}`, 415, "unsupported_media_type"},
		{"with a parameter", "application/json; charset=utf-8", `{"up_to":0}`, 200, ""},
		{"without a type", "", `{"up_to":0}`, 200, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, c.srv.URL+api.Prefix+"/app/me/chats/1/read",
				strings.NewReader(tt.body))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+c.token)
			if tt.contentType != "" {
				req.Header.Set("Content-Type", tt.contentType)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resp.Body.Close() }()
			b, _ := io.ReadAll(resp.Body)
			if resp.StatusCode != tt.status || !strings.Contains(string(b), tt.code) {
				t.Errorf("%d %s, want %d %s", resp.StatusCode, b, tt.status, tt.code)
			}
		})
	}
}

// Every route of the log repeats the scope of the app's area: another
// operator's data is as if it did not exist, and a token needs the area.
func TestAppLogScope(t *testing.T) {
	t.Parallel()
	c, l := appLogServer(t)
	ctx := t.Context()
	olive, err := c.sign.Accounts.Create(ctx, "olive", "Olive", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.sign.Accounts.SetAccess(ctx, olive.ID, "operator", []string{"me", "gone"}); err != nil {
		t.Fatal(err)
	}
	if err := c.sign.Grants(ctx); err != nil {
		t.Fatal(err)
	}
	token := func(name string, perms []rbac.Permission) *client {
		tok, err := c.sign.IssueToken(ctx, olive.ID, name, perms, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		return withToken(c, tok)
	}
	phone := token("phone", nil)
	without := token("without", []rbac.Permission{{Object: "system", Action: "read"}})
	reader := token("reader", []rbac.Permission{{Object: "app", Action: "read"}})
	appSend(t, l, "other", 1, "not yours")

	for _, route := range []struct {
		method, path string
		body         any
	}{
		{"GET", "/snapshot", nil},
		{"GET", "/chats/1/messages", nil},
		{"POST", "/chats/1/read", map[string]any{"up_to": 1}},
		{"POST", "/messages", map[string]any{"client_id": "7", "written_at": "2026-12-23T10:00:00Z", "text": "hi"}},
	} {
		t.Run(route.method+" "+route.path, func(t *testing.T) {
			for _, op := range []string{"other", "gone", "nobody"} {
				st, _, body := phone.do(route.method, "/app/"+op+route.path, route.body)
				if st != http.StatusNotFound || body["code"] != "not_found" {
					t.Errorf("%s: %d %v, want 404", op, st, body)
				}
			}
			if st, _, body := without.do(route.method, "/app/me"+route.path, route.body); st != http.StatusForbidden || body["code"] != "forbidden" {
				t.Errorf("without the area: %d %v, want 403", st, body)
			}
			if st, _, body := phone.do(route.method, "/app/me"+route.path, route.body); st != http.StatusOK && st != http.StatusCreated {
				t.Errorf("linked operator: %d %v", st, body)
			}
			// app:read reads and doesn't write.
			want := http.StatusOK
			if route.method != "GET" {
				want = http.StatusForbidden
			}
			if st, _, body := reader.do(route.method, "/app/me"+route.path, route.body); st != want {
				t.Errorf("app:read: %d %v, want %d", st, body, want)
			}
		})
	}
}
