package tools

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"

	"github.com/aurimasniekis/go-x/claude/settings"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Dial connects to a resolved server definition (see Server.Resolved) as an
// MCP client of this process: http, sse or stdio.
func Dial(ctx context.Context, d settings.MCPServer, client string) (*mcp.ClientSession, error) {
	var t mcp.Transport
	// No client timeout: the streamable transport keeps a stream open; the
	// callers' contexts bound each call.
	hc := &http.Client{Transport: headers{h: d.Headers, next: http.DefaultTransport}}
	switch d.Type {
	case settings.TransportHTTP:
		t = &mcp.StreamableClientTransport{Endpoint: d.URL, HTTPClient: hc}
	case settings.TransportSSE:
		t = &mcp.SSEClientTransport{Endpoint: d.URL, HTTPClient: hc}
	case "", settings.TransportStdio:
		// Not tied to ctx: the process lives until the session is closed.
		cmd := exec.Command(d.Command, d.Args...) //nolint:gosec,noctx // the setup's own server definition
		cmd.Env = os.Environ()
		for k, v := range d.Env {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
		t = &mcp.CommandTransport{Command: cmd}
	default:
		return nil, fmt.Errorf("mcp: transport %q is not supported here", d.Type)
	}
	return mcp.NewClient(&mcp.Implementation{Name: client, Version: "v1"}, nil).Connect(ctx, t, nil)
}

// headers adds a server's headers to every request.
type headers struct {
	h    map[string]string
	next http.RoundTripper
}

func (h headers) RoundTrip(r *http.Request) (*http.Response, error) {
	if len(h.h) > 0 {
		r = r.Clone(r.Context())
		for k, v := range h.h {
			r.Header.Set(k, v)
		}
	}
	return h.next.RoundTrip(r)
}
