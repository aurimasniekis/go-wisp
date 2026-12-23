package api_test

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/api"
	"github.com/aurimasniekis/go-wisp/internal/attachment"
)

// startUpload sends an upload's headers only, and returns the connection and
// what the server says first: 100 when it starts to read the body, or the
// answer that refuses it.
func startUpload(t *testing.T, c *client, operator string) (net.Conn, *http.Response) {
	t.Helper()
	addr := strings.TrimPrefix(c.srv.URL, "http://")
	conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_, _ = fmt.Fprintf(conn, "POST %s/attachments/%s HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\n"+
		"Content-Type: multipart/form-data; boundary=x\r\nContent-Length: 5000000\r\nExpect: 100-continue\r\n\r\n",
		api.Prefix, operator, addr, c.token)
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	res, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	return conn, res
}

func detail(res *http.Response) string {
	b, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	return string(b)
}

func uploadServer(t *testing.T) *client {
	t.Helper()
	store := attachment.New(t.TempDir())
	return newServerWith(t, func(d *api.Deps) { d.Attachments = store })
}

// TestUploadsAtOnce: an account has only so many uploads running, the next is
// refused before its body, and a client that goes away gives its place back.
func TestUploadsAtOnce(t *testing.T) {
	c := uploadServer(t)
	var held []net.Conn
	for i := range 6 {
		conn, res := startUpload(t, c, "me")
		if res.StatusCode != http.StatusContinue {
			t.Fatalf("upload %d: %d %s", i+1, res.StatusCode, detail(res))
		}
		held = append(held, conn)
	}
	_, res := startUpload(t, c, "me")
	if body := detail(res); res.StatusCode != http.StatusTooManyRequests || !strings.Contains(body, "rate_limited") {
		t.Fatalf("one too many: %d %s", res.StatusCode, body)
	}
	_ = held[0].Close()
	deadline := time.Now().Add(5 * time.Second)
	for {
		_, res := startUpload(t, c, "me")
		if res.StatusCode == http.StatusContinue {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("after a client left: %d %s", res.StatusCode, detail(res))
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestUploadUnknownOperator: an operator that doesn't exist is refused before
// the body is read.
func TestUploadUnknownOperator(t *testing.T) {
	c := uploadServer(t)
	_, res := startUpload(t, c, "other")
	if body := detail(res); res.StatusCode != http.StatusNotFound {
		t.Fatalf("%d %s", res.StatusCode, body)
	}
}
