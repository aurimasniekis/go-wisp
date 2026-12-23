package api_test

import (
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/api"
	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/config"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/setup"
)

func sendBody(client string, more map[string]any) map[string]any {
	b := map[string]any{"client_id": client, "written_at": time.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano), "text": "Is the backup done?"}
	for k, v := range more {
		b[k] = v
	}
	return b
}

func appRows(t *testing.T, l *applog.Log) []applog.Row {
	t.Helper()
	rows, _, err := l.History(t.Context(), "me", applog.QuickChat, 0, 200)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// A send is stored once; whatever repeats its client_id gets the same answer.
func TestAppSendMessage(t *testing.T) {
	t.Parallel()
	c, l := appLogServer(t)
	const client = "-4611686018427387904"
	st, _, first := c.do("POST", "/app/me/messages", sendBody(client, map[string]any{"format": "markdown", "reply_to": 4711, "chat": 1}))
	if st != http.StatusCreated || first["id"] != float64(1) || first["chat"] != float64(1) || first["client_id"] != client {
		t.Fatalf("send: %d %v", st, first)
	}
	if at, _ := first["at"].(string); !appTimePattern.MatchString(at) {
		t.Errorf("at: %v", first["at"])
	}
	for name, body := range map[string]map[string]any{
		"the same":                          sendBody(client, nil),
		"another text":                      sendBody(client, map[string]any{"text": "Something else", "chat": 9}),
		"nothing at all":                    {"client_id": client},
		"what a new message is refused for": {"client_id": client, "file": "f-1", "nonsense": true, "text": 7},
	} {
		if st, _, again := c.do("POST", "/app/me/messages", body); st != http.StatusOK || again["id"] != first["id"] || again["at"] != first["at"] {
			t.Errorf("%s: %d %v", name, st, again)
		}
	}
	rows := appRows(t, l)
	if len(rows) != 1 || rows[0].Text != "Is the backup done?" || rows[0].Format != "markdown" || rows[0].ReplyTo != 4711 ||
		rows[0].State != applog.StateQueued {
		t.Errorf("rows %+v", rows)
	}
	// What is null counts as left out; a time ahead of the clock as now.
	st, _, body := c.do("POST", "/app/me/messages", map[string]any{"client_id": "5", "chat": nil, "format": nil, "reply_to": nil, "file": nil,
		"text": "hi", "written_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)})
	if at, _ := time.Parse(time.RFC3339, body["at"].(string)); st != http.StatusCreated || time.Until(at) > time.Minute {
		t.Errorf("with nulls: %d %v", st, body)
	}
	if r := appRows(t, l)[1]; r.Format != "plain" || r.ReplyTo != 0 {
		t.Errorf("defaults: %+v", r)
	}
}

func TestAppSendRefuses(t *testing.T) {
	t.Parallel()
	c, l := appLogServer(t)
	const ok = `"client_id":"7","written_at":"2026-12-23T10:00:00Z"`
	for _, tt := range []struct {
		name, contentType, body string
		status                  int
		code                    string
	}{
		{"no body", "", ``, 422, "validation_failed"},
		{"not JSON", "", `{`, 422, "validation_failed"},
		{"not an object", "", `7`, 422, "validation_failed"},
		{"null", "", `null`, 422, "validation_failed"},
		{"no client_id", "", `{"written_at":"2026-12-23T10:00:00Z","text":"hi"}`, 422, "validation_failed"},
		{"a client_id that is a number", "", `{"client_id":7,"written_at":"2026-12-23T10:00:00Z","text":"hi"}`, 422, "validation_failed"},
		{"a client_id with a zero", "", `{"client_id":"07","written_at":"2026-12-23T10:00:00Z","text":"hi"}`, 422, "validation_failed"},
		{"no written_at", "", `{"client_id":"7","text":"hi"}`, 422, "validation_failed"},
		{"written_at null", "", `{"client_id":"7","written_at":null,"text":"hi"}`, 422, "validation_failed"},
		{"an unreadable written_at", "", `{"client_id":"7","written_at":"yesterday","text":"hi"}`, 422, "validation_failed"},
		{"no text", "", `{` + ok + `}`, 422, "validation_failed"},
		{"white space", "", `{` + ok + `,"text":" \n\t "}`, 422, "validation_failed"},
		{"too long", "", `{` + ok + `,"text":"` + strings.Repeat("ą", 8001) + `"}`, 422, "validation_failed"},
		{"another format", "", `{` + ok + `,"text":"hi","format":"html"}`, 422, "validation_failed"},
		{"reply_to nothing", "", `{` + ok + `,"text":"hi","reply_to":0}`, 422, "validation_failed"},
		{"reply_to over 32 bits", "", `{` + ok + `,"text":"hi","reply_to":2147483648}`, 422, "validation_failed"},
		{"a file that is no text", "", `{` + ok + `,"text":"hi","file":7}`, 422, "validation_failed"},
		{"a group", "", `{` + ok + `,"text":"hi","group":"1"}`, 422, "validation_failed"},
		{"an unknown field", "", `{` + ok + `,"text":"hi","txt":"hi"}`, 422, "validation_failed"},
		{"another chat", "", `{` + ok + `,"text":"hi","chat":2}`, 404, "not_found"},
		{"another type", "text/plain", `{` + ok + `,"text":"hi"}`, 415, "unsupported_media_type"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, c.srv.URL+api.Prefix+"/app/me/messages", strings.NewReader(tt.body))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+c.token)
			req.Header.Set("Content-Type", "application/json")
			if tt.contentType != "" {
				req.Header.Set("Content-Type", tt.contentType)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resp.Body.Close() }()
			b, _ := io.ReadAll(resp.Body)
			if resp.StatusCode != tt.status || !strings.Contains(string(b), `"`+tt.code+`"`) {
				t.Errorf("%d %s, want %d %s", resp.StatusCode, b, tt.status, tt.code)
			}
		})
	}
	if rows := appRows(t, l); len(rows) != 0 {
		t.Errorf("rows %+v", rows)
	}
	if st, _, body := c.do("POST", "/app/me/messages", sendBody("7", map[string]any{"text": strings.Repeat("ą", 8000)})); st != http.StatusCreated {
		t.Errorf("the longest text: %d %v", st, body)
	}
}

// Without its source in the setup the app can't send, and is told; a repeat
// still gets its answer.
func TestAppNotSetUp(t *testing.T) {
	t.Parallel()
	c, l := appLogServer(t)
	appSend(t, l, "me", 1, "before")
	st := setup.NewStores(c.db)
	if _, err := st.Config.Apply(t.Context(), "test", config.Write{Kind: setup.KindSource, ID: front.SourceAppVoice, Delete: true},
		config.Write{Kind: setup.KindSource, ID: front.SourceApp, Delete: true}); err != nil {
		t.Fatal(err)
	}
	if st, _, body := c.do("POST", "/app/me/messages", sendBody("2", nil)); st != http.StatusServiceUnavailable || body["code"] != "not_set_up" {
		t.Errorf("a send: %d %v", st, body)
	}
	if st, _, body := c.do("POST", "/app/me/messages", sendBody("1", nil)); st != http.StatusOK || body["id"] != float64(1) {
		t.Errorf("a repeat: %d %v", st, body)
	}
	_, _, info := c.do("GET", "/app", nil)
	if p, _ := info["operators"].([]any)[0].(map[string]any)["problems"].([]any); !slices.Equal(p, []any{"not_set_up"}) {
		t.Errorf("problems %v", p)
	}
}

// A database that can't store the message is a 503, so the app sends it again.
func TestAppSendNotStored(t *testing.T) {
	t.Parallel()
	c, l := appLogServer(t)
	exec := func(q string) {
		t.Helper()
		if _, err := c.db.Write().ExecContext(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE TRIGGER refuse BEFORE INSERT ON app_messages BEGIN SELECT RAISE(ABORT, 'no'); END`)
	if st, _, body := c.do("POST", "/app/me/messages", sendBody("7", nil)); st != http.StatusServiceUnavailable || body["code"] != "unavailable" {
		t.Errorf("%d %v", st, body)
	}
	exec(`DROP TRIGGER refuse`)
	if st, _, body := c.do("POST", "/app/me/messages", sendBody("7", nil)); st != http.StatusCreated || len(appRows(t, l)) != 1 {
		t.Errorf("sent again: %d %v", st, body)
	}
}
