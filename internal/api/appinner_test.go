package api_test

import (
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/rbac"

	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

// appCall adds the inner row of a tool call, and with output its item.
func appCall(t *testing.T, c *client, l *applog.Log, operator, output string) int64 {
	t.Helper()
	now := time.Now()
	ref := trace.NewID(now)
	if output != "" {
		if err := trace.Insert(t.Context(), c.db, trace.Item{ID: ref, TS: now, Trace: operator, Actor: trace.Actor{Kind: trace.ActorBrain},
			Type: "brain.tool_call", Data: map[string]any{"name": "Bash", "input": map[string]any{"command": "ls"}, "output": output}}); err != nil {
			t.Fatal(err)
		}
	}
	var row applog.Row
	if err := l.Write(t.Context(), operator, func(tx *applog.Tx) (err error) {
		row, err = tx.InsertInner(applog.Row{Kind: applog.KindToolCall, Chat: applog.QuickChat, From: applog.FromBrain, Ref: ref, Job: "j1"},
			applog.Inner{Tool: &applog.InnerTool{Name: "Bash", Input: []byte(`{"command":"ls"}`), StartedAt: "2030-01-02T10:00:00.000Z", Output: output != ""}})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return row.ID
}

// Who doesn't ask for inner rows gets the same bytes as if there were none.
func TestAppWithoutInner(t *testing.T) {
	t.Parallel()
	c, l := appLogServer(t)
	appSend(t, l, "me", 1, "Is the backup done?")
	appAnswer(t, l, "me", "Yes.")
	cursor := regexp.MustCompile(`"cursor":"[^"]*"`)
	read := func() []string {
		t.Helper()
		var out []string
		for _, path := range []string{"/app/me/snapshot", "/app/me/chats/1/messages", "/app/me/chats/1/messages?inner=false", "/app/me/chats/1/messages?limit=1"} {
			st, _, body := rawGet(c, path)
			if st != http.StatusOK {
				t.Fatalf("%s: %d %s", path, st, body)
			}
			out = append(out, cursor.ReplaceAllString(string(body), ""))
		}
		for _, path := range []string{"/app/me/events?cursor=0-0", "/app/me/events?cursor=0-0&inner=false"} {
			s := c.events(path)
			frames, _ := s.untilReady()
			s.close()
			for _, f := range frames {
				out = append(out, f.event+f.id+f.data)
			}
		}
		return out
	}
	before := read()
	for range 3 {
		appCall(t, c, l, "me", "out")
	}
	if after := read(); !slices.Equal(before, after) {
		t.Errorf("with inner rows\n%q\nwithout\n%q", after, before)
	}
}

// A token with app:read alone reads inner rows and a call's details, also one
// issued before there were any. Without the area it is forbidden.
func TestAppInner(t *testing.T) {
	t.Parallel()
	c, l, _ := appStreamServer(t, 20*time.Millisecond, 0, 0)
	account, reader := operatorAccount(t, c, "remy", "", []rbac.Permission{{Object: "app", Action: "read"}})
	_, without := operatorAccount(t, c, "wren", "", []rbac.Permission{{Object: "system", Action: "read"}})
	appSend(t, l, "me", 1, "Is the backup done?")
	if l.InnerBegun("me") {
		t.Fatal("inner rows begin by themselves")
	}
	if st, _, body := reader.do("GET", "/app/me/chats/1/messages?inner=true", nil); st != http.StatusOK || !slices.Equal(rowIDs(body["messages"]), []int{1}) {
		t.Fatalf("history: %d %v", st, body)
	}
	if !l.InnerBegun("me") {
		t.Error("asking for inner rows doesn't begin them")
	}
	call, gone, theirs := appCall(t, c, l, "me", "token=hunter2x"), appCall(t, c, l, "me", ""), appCall(t, c, l, "other", "theirs")
	_, _, body := reader.do("GET", "/app/me/chats/1/messages?inner=true&limit=2", nil)
	if !slices.Equal(rowIDs(body["messages"]), []int{int(call), int(gone)}) || body["has_more"] != true {
		t.Errorf("history: %v", body)
	}
	row := body["messages"].([]any)[0].(map[string]any)
	tool, _ := row["tool"].(map[string]any)
	if row["kind"] != "tool_call" || row["from"] != "brain" || row["job"] != "j1" || tool["name"] != "Bash" || tool["output"] != true ||
		tool["input"].(map[string]any)["command"] != "ls" {
		t.Errorf("row: %v", row)
	}
	for _, field := range []string{"text", "format", "state", "progress", "session", "task", "note", "text_cut", "via"} {
		if v, has := row[field]; has {
			t.Errorf("%s: %v", field, v)
		}
	}

	s := reader.events("/app/me/events?cursor=0-0&inner=true")
	frames, _ := s.untilReady()
	var kinds []string
	for _, f := range frames {
		if data, _ := f.envelope(t)["data"].(map[string]any); f.event == "message" {
			kinds = append(kinds, data["kind"].(string))
		}
	}
	if !slices.Equal(kinds, []string{"message", "tool_call", "tool_call"}) {
		t.Errorf("events: %v", kinds)
	}

	path := func(id any) string { return fmt.Sprintf("/app/me/tools/%v", id) }
	st, _, details := reader.do("GET", path(call), nil)
	if st != http.StatusOK || details["id"] != float64(call) || details["output"] != "token=[REDACTED]" || details["input"].(map[string]any)["command"] != "ls" {
		t.Errorf("details: %d %v", st, details)
	}
	for _, tt := range []struct {
		who    *client
		path   string
		status int
		code   string
	}{
		{reader, path(gone), http.StatusGone, "output_gone"},
		{reader, path(1), http.StatusNotFound, "call_unknown"},
		{reader, path(999), http.StatusNotFound, "call_unknown"},
		{reader, fmt.Sprintf("/app/other/tools/%d", theirs), http.StatusNotFound, "not_found"},
		{without, path(call), http.StatusForbidden, "forbidden"},
		{without, "/app/me/chats/1/messages?inner=true", http.StatusForbidden, "forbidden"},
		{without, "/app/me/events?cursor=0-0&inner=true", http.StatusForbidden, "forbidden"},
		{reader, "/app/me/chats/1/messages?inner=1", http.StatusUnprocessableEntity, "validation_failed"},
		{reader, "/app/me/events?cursor=0-0&inner=yes", http.StatusUnprocessableEntity, "validation_failed"},
	} {
		if st, _, body := tt.who.do("GET", tt.path, nil); st != tt.status || body["code"] != tt.code {
			t.Errorf("%s: %d %v, want %d %s", tt.path, st, body, tt.status, tt.code)
		}
	}

	if err := c.sign.RevokeTokens(t.Context(), account); err != nil {
		t.Fatal(err)
	}
	s.end("unauthenticated")
}
