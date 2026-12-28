package api_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/applog"
)

// uploaded is the id of a new file of the operator me.
func uploaded(c *client, body string) string {
	c.t.Helper()
	st, _, f := appUploadFile(c, "me", "text/plain", aDocument, body)
	id, _ := f["id"].(string)
	if st != http.StatusCreated {
		c.t.Fatalf("upload: %d %v", st, f)
	}
	return id
}

func withFile(client, file string, more map[string]any) map[string]any {
	b := sendBody(client, more)
	b["file"] = file
	if _, ok := more["text"]; !ok {
		delete(b, "text")
	}
	return b
}

func inJSON(v any) string { return string(must(json.Marshal(v))) }

func TestAppSendFile(t *testing.T) {
	t.Parallel()
	c, l, _ := appFilesServer(t, false)
	_, _, info := c.do("GET", "/app", nil)
	if f, _ := info["features"].([]any); !slices.Equal(f, []any{"messages", "files", "groups", "progress", "other_channels", "inner", "topics"}) {
		t.Errorf("features: %v", info["features"])
	}
	id := uploaded(c, "hello")
	st, _, sent := c.do("POST", "/app/me/messages", withFile("1", id, nil))
	file, _ := sent["file"].(map[string]any)
	if st != http.StatusCreated || file["id"] != id || file["name"] != "notes.txt" || file["kind"] != "document" || file["size"] != 5.0 {
		t.Fatalf("send: %d %v", st, sent)
	}
	if st, _, again := c.do("POST", "/app/me/messages", map[string]any{"client_id": "1"}); st != http.StatusOK ||
		inJSON(again["file"]) != inJSON(file) {
		t.Errorf("a repeat: %d %v", st, again)
	}
	rows := appRows(t, l)
	if len(rows) != 1 || rows[0].File != id || rows[0].Text != "" || rows[0].Format != "" || rows[0].Group.Key != "" {
		t.Fatalf("rows %+v", rows)
	}
	_, _, h := c.do("GET", "/app/me/chats/1/messages", nil)
	row := h["messages"].([]any)[0].(map[string]any)
	if f, _ := row["file"].(map[string]any); f["id"] != id || row["text"] != nil || row["format"] != nil {
		t.Errorf("history: %v", row)
	}
	// After retention a repeat says only which file it was.
	if _, err := c.db.Write().ExecContext(t.Context(), `UPDATE app_messages SET state = 'done'`); err != nil {
		t.Fatal(err)
	}
	if _, err := l.RemoveBefore(t.Context(), time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	st, _, again := c.do("POST", "/app/me/messages", map[string]any{"client_id": "1"})
	want := map[string]any{"id": id, "kind": "document", "size": 5.0, "gone": true}
	if st != http.StatusOK || inJSON(again["file"]) != inJSON(want) {
		t.Errorf("after retention: %d %v", st, again)
	}
}

func TestAppSendFileRefuses(t *testing.T) {
	t.Parallel()
	c, l, files := appFilesServer(t, false)
	add := func(id, kind, picture string) string {
		t.Helper()
		if err := l.AddFile(t.Context(), "me", applog.File{ID: id, Kind: kind, Name: "x", Size: 1, Picture: picture}); err != nil {
			t.Fatal(err)
		}
		return id
	}
	sentFile := uploaded(c, "a")
	if st, _, body := c.do("POST", "/app/me/messages", withFile("1", sentFile, nil)); st != http.StatusCreated {
		t.Fatalf("send: %d %v", st, body)
	}
	lost := uploaded(c, "b")
	if err := files.Remove("me", lost); err != nil {
		t.Fatal(err)
	}
	old := uploaded(c, "c")
	if _, err := l.DropUnsent(t.Context(), "me", []string{old}); err != nil {
		t.Fatal(err)
	}
	free := uploaded(c, "d")
	group := func(key string, index, size int) map[string]any {
		return map[string]any{"key": key, "index": index, "size": size}
	}
	const key = "0123456789abcdef"
	for _, tt := range []struct {
		name   string
		body   map[string]any
		status int
		code   string
	}{
		{"unknown", withFile("9", "f-01j00000000000000000000000", nil), 404, "file_unknown"},
		{"no id at all", withFile("9", "../x", nil), 404, "file_unknown"},
		{"sent", withFile("9", sentFile, nil), 409, "conflict"},
		{"a thumbnail", withFile("9", add("f-01j00000000000000000000001", "thumbnail", free), nil), 409, "conflict"},
		{"deleted", withFile("9", old, nil), 410, "file_gone"},
		{"bytes lost", withFile("9", lost, nil), 410, "file_gone"},
		{"a voice message with a text", withFile("9", add("f-01j00000000000000000000002", "voice", ""), map[string]any{"text": "x"}),
			422, "validation_failed"},
		{"a voice message in a group", withFile("9", "f-01j00000000000000000000002", map[string]any{"group": group(key, 0, 2)}),
			422, "validation_failed"},
		{"a group without a file", sendBody("9", map[string]any{"group": group(key, 0, 2)}), 422, "validation_failed"},
		{"an index over the size", withFile("9", free, map[string]any{"group": group(key, 2, 2)}), 422, "validation_failed"},
		{"a group of one", withFile("9", free, map[string]any{"group": group(key, 0, 1)}), 422, "validation_failed"},
		{"a group of eleven", withFile("9", free, map[string]any{"group": group(key, 0, 11)}), 422, "validation_failed"},
		{"a short key", withFile("9", free, map[string]any{"group": group("abc", 0, 2)}), 422, "validation_failed"},
		{"another chat", withFile("9", sentFile, map[string]any{"chat": 2}), 404, "not_found"},
	} {
		if st, _, body := c.do("POST", "/app/me/messages", tt.body); st != tt.status || body["code"] != tt.code {
			t.Errorf("%s: %d %v", tt.name, st, body)
		}
	}
	if rec, err := l.File(t.Context(), "me", lost); err != nil || !rec.Gone() {
		t.Errorf("the lost file is not marked: %+v %v", rec, err)
	}
	if n := len(appRows(t, l)); n != 1 {
		t.Fatalf("%d rows", n)
	}

	send := func(client, file string, g map[string]any) (int, map[string]any) {
		st, _, body := c.do("POST", "/app/me/messages", withFile(client, file, map[string]any{"group": g}))
		return st, body
	}
	if st, body := send("10", free, group(key, 1, 3)); st != http.StatusCreated || body["id"] != 3.0 {
		t.Fatalf("the first of a group: %d %v", st, body)
	}
	other := uploaded(c, "e")
	if st, body := send("11", other, group(key, 0, 2)); st != 422 {
		t.Errorf("another size: %d %v", st, body)
	}
	if st, body := send("11", other, group(key, 1, 3)); st != 409 {
		t.Errorf("an index twice: %d %v", st, body)
	}
	if st, body := send("11", other, group(key, 0, 3)); st != http.StatusCreated || body["id"] != 2.0 {
		t.Errorf("the refused file goes on: %d %v", st, body)
	}
}

// Damaged bytes answer 410, so that the app uploads the file again; bytes that
// can't be read now answer 503, so that it repeats.
func TestAppSendFileDamaged(t *testing.T) {
	t.Parallel()
	c, l, files := appFilesServer(t, false)
	id := uploaded(c, "hello")
	_, path, err := files.Path("me", id)
	if err != nil {
		t.Fatal(err)
	}
	meta := filepath.Join(filepath.Dir(path), "meta.json")
	if err := errors.Join(os.Rename(meta, meta+".aside"), os.Mkdir(meta, 0o700)); err != nil {
		t.Fatal(err)
	}
	if st, _, body := c.do("POST", "/app/me/messages", withFile("1", id, nil)); st != 503 || body["code"] != "unavailable" {
		t.Errorf("a read error: %d %v", st, body)
	}
	if err := errors.Join(os.Remove(meta), os.Rename(meta+".aside", meta), os.WriteFile(path, []byte("hell"), 0o600)); err != nil {
		t.Fatal(err)
	}
	if st, _, body := c.do("POST", "/app/me/messages", withFile("1", id, nil)); st != 410 || body["code"] != "file_gone" {
		t.Errorf("damaged: %d %v", st, body)
	}
	if n := len(appRows(t, l)); n != 0 {
		t.Errorf("%d rows", n)
	}
}

// The whole store missing marks nothing and stores nothing.
func TestAppSendFileWithoutStore(t *testing.T) {
	t.Parallel()
	c, l, files := appFilesServer(t, false)
	id := uploaded(c, "a")
	if err := os.Remove(filepath.Join(files.Dir, ".app")); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{id, "f-01j00000000000000000000000"} {
		if st, _, body := c.do("POST", "/app/me/messages", withFile("1", file, nil)); st != 503 || body["code"] != "files_missing" {
			t.Errorf("store missing: %d %v", st, body)
		}
	}
	if st, _, body := c.do("POST", "/app/me/messages", sendBody("2", nil)); st != http.StatusCreated {
		t.Errorf("a text meanwhile: %d %v", st, body)
	}
	if rec, err := l.File(t.Context(), "me", id); err != nil || rec.Gone() {
		t.Errorf("marked: %+v %v", rec, err)
	}
}

// Two sends of one file at once: one gets it.
func TestAppSendFileAtOnce(t *testing.T) {
	t.Parallel()
	c, l, _ := appFilesServer(t, false)
	id := uploaded(c, "a")
	var wg sync.WaitGroup
	got := make([]int, 2)
	for i, client := range []string{"1", "2"} {
		body := withFile(client, id, nil)
		wg.Go(func() { got[i], _, _ = c.do("POST", "/app/me/messages", body) })
	}
	wg.Wait()
	slices.Sort(got)
	if !slices.Equal(got, []int{201, 409}) || len(appRows(t, l)) != 1 {
		t.Errorf("%v, %d rows", got, len(appRows(t, l)))
	}
}
