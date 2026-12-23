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
	retry := res.Header.Get("Retry-After")
	if body := detail(res); res.StatusCode != http.StatusTooManyRequests || !strings.Contains(body, "rate_limited") {
		t.Fatalf("one too many: %d %s", res.StatusCode, body)
	}
	if retry != "5" {
		t.Fatalf("Retry-After of the refusal: %q, want 5", retry)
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

// accountClient is c with an API token of another account, made with the
// given role and operators.
func accountClient(t *testing.T, c *client, name, role string, operators []string) *client {
	t.Helper()
	ctx := t.Context()
	acc, err := c.sign.Accounts.Create(ctx, name, name, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.sign.Accounts.SetAccess(ctx, acc.ID, role, operators); err != nil {
		t.Fatal(err)
	}
	if err := c.sign.Grants(ctx); err != nil {
		t.Fatal(err)
	}
	tok, err := c.sign.IssueToken(ctx, acc.ID, name, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	other := *c
	other.token = tok
	return &other
}

// TestUploadRefusalOrder: an operator the caller may not see is refused as an
// unknown one is, even when every place is taken. The places are counted only
// for a caller that may upload, so a full server answers the same to both and
// the 429 tells nobody which operators exist.
func TestUploadRefusalOrder(t *testing.T) {
	c := uploadServer(t)
	// The server's 16 places: 6 for the test account and 6 and 4 for two others.
	holders := []*client{
		c,
		accountClient(t, c, "holder-a", "operator", []string{"me"}),
		accountClient(t, c, "holder-b", "operator", []string{"me"}),
	}
	for i, n := range []int{6, 6, 4} {
		for range n {
			_, res := startUpload(t, holders[i], "me")
			if res.StatusCode != http.StatusContinue {
				t.Fatalf("holder %d: %d %s", i, res.StatusCode, detail(res))
			}
		}
	}
	if _, res := startUpload(t, c, "me"); res.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("the places are not all taken: %d %s", res.StatusCode, detail(res))
	}

	stranger := accountClient(t, c, "stranger", "operator", nil)
	for _, operator := range []string{"me", "nope"} {
		_, res := startUpload(t, stranger, operator)
		if body := detail(res); res.StatusCode != http.StatusNotFound {
			t.Fatalf("operator %q with every place taken: %d %s, want 404", operator, res.StatusCode, body)
		}
	}
}
