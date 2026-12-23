package api_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/rbac"

	"github.com/aurimasniekis/go-wisp/internal/api"
	"github.com/aurimasniekis/go-wisp/internal/appfiles"
	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/attachment"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/setup"
)

// appFilesServer is a server with the app's files. The app's source, which
// comes with its gateway, is added to its setup unless bare.
func appFilesServer(t *testing.T, bare bool) (*client, *applog.Log, *attachment.Store) {
	t.Helper()
	var l *applog.Log
	files := attachment.New(filepath.Join(t.TempDir(), "attachments"))
	c := newServerWith(t, func(d *api.Deps) {
		l = d.AppLog
		d.Attachments, d.AppFiles = files, appfiles.New(d.AppLog, files, appfiles.Options{})
	})
	if !bare {
		sd, err := setup.Load(t.Context(), c.db)
		if err != nil {
			t.Fatal(err)
		}
		sd.Catalog.Sources = append(sd.Catalog.Sources, front.Source{ID: appfiles.Source, Channel: "ios", Summary: "the iOS app",
			In: "text", Out: "text", Companion: appfiles.Source})
		if err := setup.Save(t.Context(), setup.NewStores(c.db), sd, "test"); err != nil {
			t.Fatal(err)
		}
	}
	return c, l, files
}

func appHeader(json string) string { return base64.RawURLEncoding.EncodeToString([]byte(json)) }

// appUploadFile posts a body as a file. It returns the status and the answer.
func appUploadFile(c *client, operator, declared, meta, body string) (int, http.Header, map[string]any) {
	c.t.Helper()
	return appRequest(c, "POST", "/app/"+operator+"/files", body, "Content-Type", declared, "X-Wisp-File", appHeader(meta))
}

func appRequest(c *client, method, path, body string, headers ...string) (int, http.Header, map[string]any) {
	c.t.Helper()
	req, err := http.NewRequestWithContext(c.t.Context(), method, c.srv.URL+api.Prefix+path, strings.NewReader(body))
	if err != nil {
		c.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	raw, _ := io.ReadAll(res.Body)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return res.StatusCode, res.Header, out
}

const aDocument = `{"kind":"document","name":"notes.txt"}`

func TestAppFileUploadCheckDownload(t *testing.T) {
	t.Parallel()
	c, _, _ := appFilesServer(t, false)

	st, _, f := appUploadFile(c, "me", "text/plain; charset=utf-8", `{"kind":"audio","name":"../a/notes.txt","width":2,"height":3,"duration":0}`, "hello")
	if st != http.StatusCreated {
		t.Fatalf("upload: %d %v", st, f)
	}
	id, _ := f["id"].(string)
	want := map[string]any{"id": id, "kind": "audio", "name": "notes.txt", "mime": "text/plain; charset=utf-8", "size": 5.0,
		"width": 2.0, "height": 3.0, "duration": 0.0}
	if got, _ := json.Marshal(f); !appfiles.ValidID(id) || string(got) != string(must(json.Marshal(want))) {
		t.Errorf("file: %s", got)
	}
	// No declared type, and one too long, are stored as unknown.
	for _, declared := range []string{"", "a/" + strings.Repeat("b", 126)} {
		if _, _, f := appUploadFile(c, "me", declared, aDocument, "x"); f["mime"] != "application/octet-stream" {
			t.Errorf("%.20q: %v", declared, f["mime"])
		}
	}

	check := func(body, header, contentType string) (int, http.Header, map[string]any) {
		return appRequest(c, "POST", "/app/me/files/check", body, "X-Wisp-File", header, "Content-Type", contentType)
	}
	for name, tc := range map[string]struct {
		body, header, contentType string
		status                    int
		code                      any
	}{
		"fits":         {`{"size":20971520}`, appHeader(aDocument), "application/json", 204, nil},
		"one over":     {`{"size":20971521}`, appHeader(aDocument), "application/json", 413, "too_large"},
		"no header":    {`{"size":1}`, "", "application/json", 422, "validation_failed"},
		"bad header":   {`{"size":1}`, "%%", "application/json", 422, "validation_failed"},
		"bad kind":     {`{"size":1}`, appHeader(`{"kind":"x"}`), "application/json", 422, "validation_failed"},
		"no size":      {`{}`, appHeader(aDocument), "application/json", 422, "validation_failed"},
		"null size":    {`{"size":null}`, appHeader(aDocument), "application/json", 422, "validation_failed"},
		"unknown":      {`{"size":1,"kind":"x"}`, appHeader(aDocument), "application/json", 422, "validation_failed"},
		"not JSON":     {`{`, appHeader(aDocument), "application/json", 422, "validation_failed"},
		"another type": {`{"size":1}`, appHeader(aDocument), "text/plain", 415, "unsupported_media_type"},
	} {
		if st, _, body := check(tc.body, tc.header, tc.contentType); st != tc.status || body["code"] != tc.code {
			t.Errorf("check %s: %d %v", name, st, body)
		}
	}

	st, ct, raw := rawGet(c, "/app/me/files/"+id)
	if st != http.StatusOK || ct != "application/octet-stream" || string(raw) != "hello" {
		t.Errorf("download: %d %s %q", st, ct, raw)
	}
	for _, unknown := range []string{"nothing", "f-01j00000000000000000000000", strings.ToUpper(id)} {
		if st, _, body := appRequest(c, "GET", "/app/me/files/"+unknown, ""); st != 404 || body["code"] != "file_unknown" {
			t.Errorf("%s: %d %v", unknown, st, body)
		}
	}
	// What the console's route stores isn't the app's.
	if st, _, body := appRequest(c, "GET", "/app/me/files/check", ""); st != 404 || body["code"] != "file_unknown" {
		t.Errorf("check as a file: %d %v", st, body)
	}
}

func TestAppFilesNotSetUp(t *testing.T) {
	t.Parallel()
	c, _, _ := appFilesServer(t, true)
	if st, _, body := appUploadFile(c, "me", "text/plain", aDocument, "x"); st != 503 || body["code"] != "not_set_up" {
		t.Errorf("upload: %d %v", st, body)
	}
	if st, _, body := appRequest(c, "POST", "/app/me/files/check", `{"size":1}`, "X-Wisp-File", appHeader(aDocument)); st != 503 || body["code"] != "not_set_up" {
		t.Errorf("check: %d %v", st, body)
	}
}

func TestAppFilesTooManyUnsent(t *testing.T) {
	t.Parallel()
	c, l, _ := appFilesServer(t, false)
	// The first upload makes the store's marker.
	appUploadFile(c, "me", "text/plain", aDocument, "x")
	for i := range appfiles.UnsentFiles - 1 {
		if err := l.AddFile(t.Context(), "me", applog.File{ID: "f-" + strings.Repeat("0", 23) + string(rune('a'+i/26)) + string(rune('a'+i%26)) + "0",
			Kind: "document", Size: 1}); err != nil {
			t.Fatal(err)
		}
	}
	st, h, body := appUploadFile(c, "me", "text/plain", aDocument, "x")
	if st != 429 || body["code"] != "rate_limited" || h.Get("Retry-After") != "60" {
		t.Errorf("upload: %d %v %v", st, h, body)
	}
	st, h, body = appRequest(c, "POST", "/app/me/files/check", `{"size":1}`, "X-Wisp-File", appHeader(aDocument))
	if st != 429 || body["code"] != "rate_limited" || h.Get("Retry-After") != "60" {
		t.Errorf("check: %d %v %v", st, h, body)
	}
}

// Every file route repeats the app area's scope: another operator, a removed
// one included, is a 404, and a token without the area a 403.
func TestAppFilesScope(t *testing.T) {
	t.Parallel()
	c, _, _ := appFilesServer(t, false)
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
	all, err := c.sign.IssueToken(ctx, olive.ID, "phone", nil, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	other, err := c.sign.IssueToken(ctx, olive.ID, "system only", []rbac.Permission{{Object: "system", Action: "read"}}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	reads, err := c.sign.IssueToken(ctx, olive.ID, "read only", []rbac.Permission{{Object: "app", Action: "read"}}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	_, _, f := appUploadFile(c, "me", "text/plain", aDocument, "x")
	id, _ := f["id"].(string)
	routes := []struct{ method, path, body string }{
		{"POST", "/app/%s/files", "x"},
		{"POST", "/app/%s/files/check", `{"size":1}`},
		{"GET", "/app/%s/files/" + id, ""},
		{"HEAD", "/app/%s/files/" + id, ""},
	}
	for _, r := range routes {
		send := func(token, operator string) (int, map[string]any) {
			st, _, body := appRequest(withToken(c, token), r.method, strings.Replace(r.path, "%s", operator, 1), r.body,
				"X-Wisp-File", appHeader(aDocument))
			return st, body
		}
		for _, operator := range []string{"other", "gone"} {
			if st, body := send(all, operator); st != 404 || r.method != "HEAD" && body["code"] != "not_found" {
				t.Errorf("%s %s of %s: %d %v", r.method, r.path, operator, st, body)
			}
		}
		if st, body := send(other, "me"); st != 403 || r.method != "HEAD" && body["code"] != "forbidden" {
			t.Errorf("%s %s without the area: %d %v", r.method, r.path, st, body)
		}
		if st, body := send(reads, "me"); (r.method == "POST") != (st == 403) {
			t.Errorf("%s %s with app:read: %d %v", r.method, r.path, st, body)
		}
		if st, _ := send(all, "me"); st >= 300 {
			t.Errorf("%s %s of me: %d", r.method, r.path, st)
		}
	}
}

// A browser session uploads only with the CSRF token.
func TestAppFilesSession(t *testing.T) {
	t.Parallel()
	c, _, _ := appFilesServer(t, false)
	ctx := t.Context()
	h, err := c.sign.Hasher.Hash(ctx, "correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	sam, err := c.sign.Accounts.Create(ctx, "sam", "Sam", h)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.sign.Accounts.SetAccess(ctx, sam.ID, "operator", []string{"me"}); err != nil {
		t.Fatal(err)
	}
	if err := c.sign.Grants(ctx); err != nil {
		t.Fatal(err)
	}
	jar, _ := cookiejar.New(nil)
	b := &browser{t: t, c: c, http: &http.Client{Jar: jar}}
	if st, me := b.do("POST", "/auth/login", map[string]any{"username": "sam", "password": "correct horse battery"}); st != http.StatusOK {
		t.Fatalf("sign-in: %d %v", st, me)
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, c.srv.URL+api.Prefix+"/app/me/files", bytes.NewReader([]byte("x")))
	req.Header.Set("Origin", "http://127.0.0.1")
	req.Header.Set("X-Wisp-File", appHeader(aDocument))
	res, err := b.http.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Errorf("without the CSRF token: %d", res.StatusCode)
	}
}

// One file in two rows: both show it, and when its bytes are missing the first
// download marks it gone, both come again and the file answers 410.
func TestAppFileInTwoRows(t *testing.T) {
	t.Parallel()
	c, l, files := appFilesServer(t, false)
	_, _, f := appUploadFile(c, "me", "text/plain", aDocument, "x")
	id, _ := f["id"].(string)
	if err := l.Write(t.Context(), "me", func(tx *applog.Tx) error {
		row := applog.Row{Chat: applog.QuickChat, From: applog.FromAssistant, File: id}
		_, err := tx.Insert(row, row)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	rows := func() []any {
		_, _, h := c.do("GET", "/app/me/chats/1/messages", nil)
		return h["messages"].([]any)
	}
	for _, r := range rows() {
		file, _ := r.(map[string]any)["file"].(map[string]any)
		if file["id"] != id || file["name"] != "notes.txt" || file["gone"] != nil {
			t.Errorf("row: %v", r)
		}
	}
	if err := files.Remove("me", id); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if st, _, body := appRequest(c, "GET", "/app/me/files/"+id, ""); st != 410 || body["code"] != "file_gone" {
			t.Errorf("download: %d %v", st, body)
		}
	}
	for _, r := range rows() {
		row := r.(map[string]any)
		file, _ := row["file"].(map[string]any)
		if row["rev"] != 2.0 || file["gone"] != true || file["name"] != "notes.txt" || file["size"] != 1.0 {
			t.Errorf("row after: %v", r)
		}
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}
