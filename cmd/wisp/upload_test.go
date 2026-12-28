package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/changefeed"
	"github.com/aurimasniekis/go-x/httpserver"
	"github.com/aurimasniekis/go-x/keyring"
	"github.com/aurimasniekis/go-x/pubsub"

	"github.com/aurimasniekis/go-wisp/internal/api"
	"github.com/aurimasniekis/go-wisp/internal/attachment"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/secrets"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/signin"
	"github.com/aurimasniekis/go-wisp/internal/store/storetest"
)

const (
	uploadPassword = "correct horse battery staple"
	uploadOrigin   = "http://127.0.0.1"
	// shortTimeout stands in for the server's read and write timeouts: the
	// routes with limits of their own must outlast it.
	shortTimeout = 300 * time.Millisecond
)

// uploadServer serves the API behind serve's middleware and server, and
// returns its address with short timeouts, its address with the usual ones
// and an API token.
func uploadServer(t *testing.T) (base, usual, token string) {
	t.Helper()
	ctx := t.Context()
	dir := t.TempDir()
	storetest.Seed(t, filepath.Join(dir, "wisp.db"))
	conn, err := openDB(ctx, filepath.Join(dir, "wisp.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	sd := setup.Default()
	sd.Operators = []persona.Operator{{ID: "me", Name: "Sam Example", CallAs: "Sam"}}
	if _, err := setup.Seed(ctx, setup.NewStores(conn), sd, "test"); err != nil {
		t.Fatal(err)
	}
	kr, err := secrets.OpenKeyring(ctx, conn, bytes.Repeat([]byte{1}, keyring.KEKSize))
	if err != nil {
		t.Fatal(err)
	}
	sign, err := signin.New(ctx, signin.Config{DB: conn, Keyring: kr, PublicURL: uploadOrigin, Prefix: api.Prefix + "/auth"})
	if err != nil {
		t.Fatal(err)
	}
	hash, err := hashPassword(ctx, sign, uploadPassword)
	if err != nil {
		t.Fatal(err)
	}
	acc, err := sign.Accounts.Create(ctx, "sam", "Sam", hash)
	if err != nil {
		t.Fatal(err)
	}
	if err := sign.Grants(ctx); err != nil {
		t.Fatal(err)
	}
	token, err = sign.IssueToken(ctx, acc.ID, "tests", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.DiscardHandler)
	_, metrics, err := newObs(dir, log)
	if err != nil {
		t.Fatal(err)
	}
	bus := pubsub.New[changefeed.Change]()
	h, _ := api.Handler(&api.Deps{DB: conn, Bus: bus, Log: log, SignIn: sign, Kinds: setup.Kinds,
		Attachments: attachment.New(filepath.Join(dir, "attachments"))})
	mux := http.NewServeMux()
	mux.Handle(api.Prefix+"/auth/", sign.Handler())
	mux.Handle(api.Prefix+"/", h)
	handler := consoleMiddleware(log, nil)(metrics.HTTPMiddleware(mux))
	serve := func(cfg httpserver.Config) string {
		srv := httptest.NewUnstartedServer(nil)
		srv.Config = httpserver.New(handler, cfg)
		srv.Start()
		t.Cleanup(srv.Close)
		return srv.URL
	}
	return serve(httpserver.Config{ReadTimeout: shortTimeout, WriteTimeout: shortTimeout}), serve(httpserver.Config{}), token
}

func multipartFile(t *testing.T, size int) (body []byte, contentType string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile("file", "big.bin")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write(make([]byte, size))
	_ = mw.Close()
	return buf.Bytes(), mw.FormDataContentType()
}

// trickle sends b evenly over a time.
type trickle struct {
	b     []byte
	total int
	over  time.Duration
}

func (s *trickle) Read(p []byte) (int, error) {
	if len(s.b) == 0 {
		return 0, io.EOF
	}
	n := copy(p, s.b)
	s.b = s.b[n:]
	time.Sleep(s.over * time.Duration(n) / time.Duration(s.total))
	return n, nil
}

func send(t *testing.T, c *http.Client, method, url, contentType string, body io.Reader, header ...string) (int, map[string]any) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, url, body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", contentType)
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	res, err := c.Do(req) //nolint:gosec // the test's own server
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	var out map[string]any
	_ = json.NewDecoder(res.Body).Decode(&out)
	return res.StatusCode, out
}

// TestUploadLimits: the upload route takes a whole file, however slowly it
// comes, and every other route keeps the usual limit.
func TestUploadLimits(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	base, usual, token := uploadServer(t)
	files := base + api.Prefix + "/attachments/me"
	auth := []string{"Authorization", "Bearer " + token}

	for name, size := range map[string]int{"5 MiB": 5 << 20, "20 MiB": attachment.MaxSize} {
		t.Run(name, func(t *testing.T) {
			body, ct := multipartFile(t, size)
			code, out := send(t, http.DefaultClient, http.MethodPost, files, ct, bytes.NewReader(body), auth...)
			if code != http.StatusCreated || out["size"] != float64(size) {
				t.Fatalf("upload: %d %v", code, out)
			}
			// The download outlasts the write timeout: the client reads late.
			req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, files+"/"+out["id"].(string), nil)
			req.Header.Set("Authorization", "Bearer "+token)
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = res.Body.Close() }()
			time.Sleep(2 * shortTimeout)
			n, err := io.Copy(io.Discard, res.Body)
			if err != nil || n != int64(size) {
				t.Fatalf("download: %d bytes, %v", n, err)
			}
		})
	}

	t.Run("slow", func(t *testing.T) {
		body, ct := multipartFile(t, 2<<20)
		// Longer than the server's timeouts and than Huma's 5 s for a body.
		slow := &trickle{b: body, total: len(body), over: 6 * time.Second}
		code, out := send(t, http.DefaultClient, http.MethodPost, files, ct, slow, auth...)
		if code != http.StatusCreated {
			t.Fatalf("upload: %d %v", code, out)
		}
	})

	t.Run("21 MiB", func(t *testing.T) {
		body, ct := multipartFile(t, 21<<20)
		code, out := send(t, http.DefaultClient, http.MethodPost, files, ct, bytes.NewReader(body), auth...)
		if code != http.StatusRequestEntityTooLarge || out["detail"] != "the file is too large: the most is 20.0 MB" {
			t.Fatalf("with a length: %d %v", code, out)
		}
		code, out = send(t, http.DefaultClient, http.MethodPost, files, ct, io.MultiReader(bytes.NewReader(body)), auth...)
		if code != http.StatusRequestEntityTooLarge || out["detail"] != "the file is too large: the most is 20.0 MB" {
			t.Fatalf("without a length: %d %v", code, out)
		}
	})

	t.Run("one byte over 20 MiB", func(t *testing.T) {
		body, ct := multipartFile(t, attachment.MaxSize+1)
		code, out := send(t, http.DefaultClient, http.MethodPost, files, ct, bytes.NewReader(body), auth...)
		if code != http.StatusUnprocessableEntity || out["detail"] != "the file is just over 20.0 MB: the most is 20.0 MB" {
			t.Fatalf("%d %v", code, out)
		}
	})

	t.Run("other routes keep 1 MiB", func(t *testing.T) {
		body := []byte(`{"text":"` + strings.Repeat("a", 1<<20) + `"}`)
		for _, path := range []string{"/chat/me/messages", "/auth/login", "/attachments/me/f-1"} {
			for name, r := range map[string]io.Reader{"length": bytes.NewReader(body), "chunked": io.MultiReader(bytes.NewReader(body))} {
				code, out := send(t, http.DefaultClient, http.MethodPost, base+api.Prefix+path, "application/json", r,
					append(auth, "Origin", uploadOrigin)...)
				// Without a length a route learns it only by reading: one
				// that takes no such body answers its own way, and
				// sign-in calls what it could not read bad JSON.
				refused := code == http.StatusRequestEntityTooLarge || name == "chunked" && code >= 400 && code < 500
				if !refused {
					t.Errorf("%s (%s): %d %v", path, name, code, out)
				}
			}
		}
	})

	t.Run("browser session", func(t *testing.T) {
		// Checking a password takes longer than the short timeouts allow.
		jar, err := cookiejar.New(nil)
		if err != nil {
			t.Fatal(err)
		}
		c := &http.Client{Jar: jar}
		login := `{"username":"sam","password":"` + uploadPassword + `"}`
		code, me := send(t, c, http.MethodPost, usual+api.Prefix+"/auth/login", "application/json", strings.NewReader(login), "Origin", uploadOrigin)
		if code != http.StatusOK {
			t.Fatalf("login: %d %v", code, me)
		}
		csrf, _ := me["csrf_token"].(string)
		body, ct := multipartFile(t, 2<<20)
		usualFiles := usual + api.Prefix + "/attachments/me"
		if code, out := send(t, c, http.MethodPost, usualFiles, ct, bytes.NewReader(body), "Origin", uploadOrigin); code != http.StatusForbidden {
			t.Fatalf("without the CSRF token: %d %v", code, out)
		}
		if code, out := send(t, c, http.MethodPost, usualFiles, ct, bytes.NewReader(body), "Origin", uploadOrigin, "X-CSRF-Token", csrf); code != http.StatusCreated {
			t.Fatalf("with the CSRF token: %d %v", code, out)
		}
	})

	t.Run("refused before the body", func(t *testing.T) {
		conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", strings.TrimPrefix(base, "http://"))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close() }()
		// Only the headers are ever sent.
		_, _ = io.WriteString(conn, "POST "+api.Prefix+"/attachments/me HTTP/1.1\r\nHost: 127.0.0.1\r\n"+
			"Content-Type: multipart/form-data; boundary=x\r\nContent-Length: 5000000\r\n\r\n")
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		res, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != http.StatusUnauthorized && res.StatusCode != http.StatusForbidden {
			t.Fatalf("status %d", res.StatusCode)
		}
	})

	if left, _ := filepath.Glob(filepath.Join(tmp, "multipart-*")); len(left) > 0 {
		t.Errorf("temporary upload files left behind: %d", len(left))
	}
}
