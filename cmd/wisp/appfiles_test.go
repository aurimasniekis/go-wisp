package main

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/keyring"

	"github.com/aurimasniekis/go-wisp/internal/api"
	"github.com/aurimasniekis/go-wisp/internal/appfiles"
	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/attachment"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/secrets"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/signin"
)

// appFilesRig is the API behind the middleware of wisp serve, with the app's
// files.
type appFilesRig struct {
	t     *testing.T
	url   string
	token string
	log   *applog.Log
	files *appfiles.Files
	store *attachment.Store
}

// newAppFilesRig serves with short server timeouts, which the app's file
// routes replace with their own.
func newAppFilesRig(t *testing.T, idle time.Duration) *appFilesRig {
	t.Helper()
	ctx := t.Context()
	dir := t.TempDir()
	db, err := openDB(ctx, filepath.Join(dir, "wisp.db"))
	must(t, err)
	t.Cleanup(func() { _ = db.Close() })
	log, err := applog.Open(ctx, db, applog.Options{})
	must(t, err)
	t.Cleanup(func() { _ = log.Close() })
	sd := setup.Default()
	sd.Operators = []persona.Operator{{ID: "me", Name: "Sam Example", CallAs: "Sam"}}
	sd.Catalog.Sources = append(sd.Catalog.Sources, front.Source{ID: appfiles.Source, Channel: "ios", Summary: "the iOS app", In: "text", Out: "text", Companion: appfiles.Source})
	_, err = setup.Seed(ctx, setup.NewStores(db), sd, "test")
	must(t, err)
	must(t, api.EnsureAppServerID(ctx, db))
	kek := make([]byte, keyring.KEKSize)
	_, _ = rand.Read(kek)
	kr, err := secrets.OpenKeyring(ctx, db, kek)
	must(t, err)
	sign, err := signin.New(ctx, signin.Config{DB: db, Keyring: kr, PublicURL: "http://127.0.0.1", Prefix: api.Prefix + "/auth"})
	must(t, err)
	acc, err := sign.Accounts.Create(ctx, "tester", "Tester", "")
	must(t, err)
	must(t, sign.Grants(ctx))
	token, err := sign.IssueToken(ctx, acc.ID, "tests", nil, 0)
	must(t, err)

	files := attachment.New(filepath.Join(dir, "attachments"))
	r := &appFilesRig{t: t, token: token, log: log, store: files, files: appfiles.New(log, files, appfiles.Options{})}
	h, _ := api.Handler(&api.Deps{DB: db, SignIn: sign, AppLog: log, Attachments: files, AppFiles: r.files, AppUploadIdle: idle, Version: "test"})
	mux := http.NewServeMux()
	mux.Handle(api.Prefix+"/", h)
	srv := httptest.NewUnstartedServer(consoleMiddleware(slog.New(slog.DiscardHandler), nil)(mux))
	srv.Config.ReadTimeout, srv.Config.WriteTimeout = 2*time.Second, 2*time.Second
	srv.Start()
	t.Cleanup(srv.Close)
	r.url = srv.URL + api.Prefix + "/app/me/files"
	return r
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func meta(json string) string { return base64.RawURLEncoding.EncodeToString([]byte(json)) }

var documentMeta = meta(`{"kind":"document","name":"data.bin"}`)

type answered struct {
	status int
	header http.Header
	body   []byte
}

func (a answered) code() string {
	var p struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(a.body, &p)
	return p.Code
}

func (r *appFilesRig) do(method, url string, body io.Reader, length int64, headers ...string) answered {
	r.t.Helper()
	req, err := http.NewRequestWithContext(r.t.Context(), method, url, body)
	must(r.t, err)
	req.ContentLength = length
	req.Header.Set("Authorization", "Bearer "+r.token)
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	res, err := http.DefaultClient.Do(req)
	must(r.t, err)
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(res.Body)
	must(r.t, err)
	return answered{res.StatusCode, res.Header, b}
}

func (r *appFilesRig) upload(b []byte) answered {
	r.t.Helper()
	return r.do("POST", r.url, bytes.NewReader(b), int64(len(b)), "X-Wisp-File", documentMeta, "Content-Type", "application/x-test")
}

// open writes a request's head on a connection of its own, to say or to send
// less than a client library would.
func (r *appFilesRig) open(path string, headers ...string) (net.Conn, *bufio.Reader) {
	r.t.Helper()
	host, _, _ := strings.Cut(strings.TrimPrefix(r.url, "http://"), "/")
	c, err := (&net.Dialer{}).DialContext(r.t.Context(), "tcp", host)
	must(r.t, err)
	r.t.Cleanup(func() { _ = c.Close() })
	must(r.t, c.SetDeadline(time.Now().Add(30*time.Second)))
	head := fmt.Sprintf("POST %s HTTP/1.1\r\nHost: wisp\r\nAuthorization: Bearer %s\r\n", path, r.token)
	for i := 0; i+1 < len(headers); i += 2 {
		head += headers[i] + ": " + headers[i+1] + "\r\n"
	}
	_, err = io.WriteString(c, head+"\r\n")
	must(r.t, err)
	return c, bufio.NewReader(c)
}

func (r *appFilesRig) read(br *bufio.Reader) answered {
	r.t.Helper()
	res, err := http.ReadResponse(br, nil)
	must(r.t, err)
	defer func() { _ = res.Body.Close() }()
	b, _ := io.ReadAll(res.Body)
	return answered{res.StatusCode, res.Header, b}
}

func (r *appFilesRig) folders() int {
	entries, _ := os.ReadDir(filepath.Join(r.store.Dir, "me"))
	return len(entries)
}

func TestAppFilesSizes(t *testing.T) {
	t.Parallel()
	r := newAppFilesRig(t, 0)
	for _, size := range []int{5 << 20, 20 << 20} {
		b := make([]byte, size)
		_, _ = rand.Read(b)
		a := r.upload(b)
		if a.status != http.StatusCreated {
			t.Fatalf("%d MiB: %d %s", size>>20, a.status, a.body)
		}
		var f api.AppFile
		must(t, json.Unmarshal(a.body, &f))
		if f.Size != int64(size) || f.Name != "data.bin" || f.MIME != "application/x-test" || f.Kind != "document" {
			t.Errorf("%+v", f)
		}
		url := r.url + "/" + f.ID

		d := r.do("GET", url, nil, 0)
		if d.status != http.StatusOK || !bytes.Equal(d.body, b) {
			t.Fatalf("download: %d, %d bytes", d.status, len(d.body))
		}
		for name, want := range map[string]string{"Content-Type": "application/octet-stream", "Content-Disposition": "attachment",
			"X-Content-Type-Options": "nosniff", "Cache-Control": "no-store, no-transform", "Etag": `"` + f.ID + `"`,
			"Content-Length": fmt.Sprint(size)} {
			if got := d.header.Get(name); got != want {
				t.Errorf("%s: %q, want %q", name, got, want)
			}
		}
		if h := r.do("HEAD", url, nil, 0); h.status != http.StatusOK || len(h.body) != 0 || h.header.Get("Content-Length") != fmt.Sprint(size) {
			t.Errorf("head: %d %v", h.status, h.header)
		}
		part := r.do("GET", url, nil, 0, "Range", "bytes=100-199", "If-Range", `"`+f.ID+`"`)
		if part.status != http.StatusPartialContent || !bytes.Equal(part.body, b[100:200]) || part.header.Get("Content-Length") != "100" {
			t.Errorf("range: %d, %d bytes", part.status, len(part.body))
		}
		if a := r.do("GET", url, nil, 0, "Range", "bytes=0-1,5-6"); a.status != http.StatusOK || len(a.body) != size {
			t.Errorf("several ranges: %d, %d bytes", a.status, len(a.body))
		}
		if a := r.do("GET", url, nil, 0, "Range", "bytes=100-199", "If-Range", `"other"`); a.status != http.StatusOK || len(a.body) != size {
			t.Errorf("if-range of another: %d, %d bytes", a.status, len(a.body))
		}
		if a := r.do("GET", url, nil, 0, "Range", fmt.Sprintf("bytes=%d-", size)); a.status != http.StatusRequestedRangeNotSatisfiable {
			t.Errorf("outside: %d", a.status)
		}
	}
}

func TestAppFilesRefusedUploads(t *testing.T) {
	t.Parallel()
	r := newAppFilesRig(t, 0)
	// One byte over, which the handler answers, and far over, which the limit
	// before it does: the same code.
	for _, size := range []int{20<<20 + 1, 21<<20 + 1} {
		c, br := r.open(api.Prefix+"/app/me/files", "Content-Length", fmt.Sprint(size), "X-Wisp-File", documentMeta, "Expect", "100-continue")
		if a := r.read(br); a.status != http.StatusRequestEntityTooLarge || a.code() != "too_large" {
			t.Errorf("%d bytes: %d %s", size, a.status, a.body)
		}
		_ = c.Close()
	}
	for name, tc := range map[string]struct {
		headers []string
		status  int
		code    string
	}{
		"no length":  {[]string{"X-Wisp-File", documentMeta}, 411, "length_required"},
		"chunked":    {[]string{"X-Wisp-File", documentMeta, "Transfer-Encoding", "chunked", "Expect", "100-continue"}, 411, "length_required"},
		"no header":  {[]string{"Content-Length", "5000000", "Expect", "100-continue"}, 422, "validation_failed"},
		"wrong kind": {[]string{"Content-Length", "5000000", "X-Wisp-File", meta(`{"kind":"video"}`), "Expect", "100-continue"}, 422, "validation_failed"},
		"no token":   {[]string{"Content-Length", "5000000", "Expect", "100-continue", "Authorization", "Bearer wisp_at_none"}, 401, "unauthenticated"},
	} {
		if name == "no token" {
			r := *r
			r.token = "wisp_at_none"
			_, br := r.open(api.Prefix+"/app/me/files", tc.headers[:4]...)
			if a := r.read(br); a.status != tc.status || a.code() != tc.code {
				t.Errorf("%s: %d %s", name, a.status, a.body)
			}
			continue
		}
		c, br := r.open(api.Prefix+"/app/me/files", tc.headers...)
		a := r.read(br)
		if a.status != tc.status || a.code() != tc.code || a.header.Get("Connection") != "" && a.header.Get("Connection") != "close" {
			t.Errorf("%s: %d %s", name, a.status, a.body)
		}
		_ = c.Close()
	}
	if a := r.upload(nil); a.status != 422 || a.code() != "bad_file" {
		t.Errorf("empty: %d %s", a.status, a.body)
	}
	if n := r.folders(); n != 0 {
		t.Errorf("refused uploads left %d folders", n)
	}
}

// An upload may take longer than the server gives a request, as long as it
// keeps sending; one that stalls ends, and frees its room.
func TestAppFilesSlowAndStalled(t *testing.T) {
	t.Parallel()
	r := newAppFilesRig(t, 1500*time.Millisecond)
	path := api.Prefix + "/app/me/files"
	c, br := r.open(path, "Content-Length", "6", "X-Wisp-File", documentMeta)
	for _, b := range []string{"a", "b", "c", "d", "e", "f"} {
		time.Sleep(600 * time.Millisecond) // 3.6 s in all, over the server's 2 s
		_, err := io.WriteString(c, b)
		must(t, err)
	}
	if a := r.read(br); a.status != http.StatusCreated {
		t.Fatalf("slow: %d %s", a.status, a.body)
	}

	started := time.Now()
	c, br = r.open(path, "Content-Length", "1000", "X-Wisp-File", documentMeta)
	_, err := io.WriteString(c, "half")
	must(t, err)
	a := r.read(br)
	if a.status != http.StatusRequestTimeout || a.code() != "upload_timeout" {
		t.Errorf("stalled: %d %s", a.status, a.body)
	}
	if took := time.Since(started); took > 10*time.Second {
		t.Errorf("stalled for %s", took)
	}
	if n := r.folders(); n != 1 {
		t.Errorf("%d folders, want the slow upload's alone", n)
	}

	// The phone that vanishes leaves nothing either.
	c, _ = r.open(path, "Content-Length", "1000", "X-Wisp-File", documentMeta)
	_, err = io.WriteString(c, "half")
	must(t, err)
	must(t, c.Close())
	for deadline := time.Now().Add(10 * time.Second); r.folders() != 1; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%d folders after a broken upload", r.folders())
		}
	}
}

func TestAppFilesMissingStore(t *testing.T) {
	t.Parallel()
	r := newAppFilesRig(t, 0)
	var f api.AppFile
	a := r.upload([]byte("x"))
	must(t, json.Unmarshal(a.body, &f))
	check := appFilesCheck(r.files)
	must(t, check.Func(t.Context()))
	must(t, os.Rename(r.store.Dir, r.store.Dir+".away"))
	if a := r.upload([]byte("x")); a.status != 503 || a.code() != "files_missing" {
		t.Errorf("upload: %d %s", a.status, a.body)
	}
	if a := r.do("GET", r.url+"/"+f.ID, nil, 0); a.status != 503 || a.code() != "files_missing" {
		t.Errorf("download: %d %s", a.status, a.body)
	}
	if a := r.do("POST", r.url+"/check", strings.NewReader(`{"size":1}`), 10, "X-Wisp-File", documentMeta); a.status != 503 || a.code() != "files_missing" {
		t.Errorf("check: %d %s", a.status, a.body)
	}
	who := r.do("GET", strings.TrimSuffix(r.url, "/me/files"), nil, 0)
	if !strings.Contains(string(who.body), `"problems":["files_missing"]`) {
		t.Errorf("problems: %s", who.body)
	}
	if err := check.Func(t.Context()); err == nil || !strings.Contains(err.Error(), r.files.Marker()) {
		t.Errorf("health: %v", err)
	}
	must(t, os.Rename(r.store.Dir+".away", r.store.Dir))
	if a := r.do("GET", r.url+"/"+f.ID, nil, 0); a.status != 200 || string(a.body) != "x" {
		t.Errorf("back: %d %s", a.status, a.body)
	}
}

// Retention: with conversations.keep the app's rows and their files go by their
// own rule, and the other channels' files by age as before.
func TestAppFilesPrune(t *testing.T) {
	t.Parallel()
	r := newAppFilesRig(t, 0)
	ctx := t.Context()
	db, err := openDB(ctx, filepath.Join(t.TempDir(), "other.db"))
	must(t, err)
	t.Cleanup(func() { _ = db.Close() })
	sd := setup.Default()
	sd.Operators = []persona.Operator{{ID: "me", Name: "Sam Example", CallAs: "Sam"}}
	sd.Conversations.Keep = 24 * time.Hour
	_, err = setup.Seed(ctx, setup.NewStores(db), sd, "test")
	must(t, err)

	var shown, unsent api.AppFile
	must(t, json.Unmarshal(r.upload([]byte("shown")).body, &shown))
	must(t, json.Unmarshal(r.upload([]byte("unsent")).body, &unsent))
	must(t, r.log.Write(ctx, "me", func(tx *applog.Tx) error {
		_, err := tx.Insert(applog.Row{Chat: applog.QuickChat, From: applog.FromAssistant, File: shown.ID})
		return err
	}))
	web, err := r.store.Save(attachment.Attachment{Operator: "me", Kind: "document", Source: "web_chat"}, strings.NewReader("x"))
	must(t, err)

	quiet := slog.New(slog.DiscardHandler)
	prune := func(later time.Duration) {
		pruneOnce(ctx, db, nil, r.store, r.files, nil, quiet, time.Now().Add(later))
	}
	has := func(id string) bool { _, err := r.store.Get("me", id); return err == nil }
	prune(0)
	if !has(shown.ID) || !has(unsent.ID) || !has(web.ID) {
		t.Fatal("young files went")
	}
	// The log's clock is the real one, so its row is pruned by the cutoff, and
	// the attachments by their age against it.
	prune(48 * time.Hour)
	if has(shown.ID) || has(web.ID) || !has(unsent.ID) {
		t.Errorf("shown %v, web %v, unsent %v: want only the unsent file", has(shown.ID), has(web.ID), has(unsent.ID))
	}
	snap, err := r.log.Snapshot(ctx, "me", 10)
	must(t, err)
	if snap.RemovedUpTo != 1 || len(snap.Chats[0].Rows) != 0 {
		t.Errorf("log: %+v", snap)
	}
}
