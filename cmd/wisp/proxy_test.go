package main

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/httpmw"
)

// TestClientAddress runs requests through the console's middleware: a
// forwarding header counts only from a trusted proxy.
func TestClientAddress(t *testing.T) {
	const ranges = "10.0.0.0/8, 2001:db8:ffff::/48,::ffff:172.16.0.0/108"
	for name, tt := range map[string]struct {
		proxies, peer string
		xff           []string
		want          string
	}{
		"nothing trusted":             {"", "10.0.0.1:1234", []string{"192.0.2.1"}, "10.0.0.1"},
		"untrusted peer":              {ranges, "203.0.113.7:1234", []string{"192.0.2.1"}, "203.0.113.7"},
		"untrusted peer, proxy claim": {ranges, "203.0.113.7:1234", []string{"192.0.2.1, 10.0.0.1"}, "203.0.113.7"},
		"untrusted IPv6 peer":         {ranges, "[2001:db8::7]:1234", []string{"192.0.2.1"}, "2001:db8::7"},
		"trusted peer":                {ranges, "10.0.0.1:1234", []string{"203.0.113.7"}, "203.0.113.7"},
		"trusted peer, no header":     {ranges, "10.0.0.1:1234", nil, "10.0.0.1"},
		"forged prefix":               {ranges, "10.0.0.1:1234", []string{"192.0.2.1, 203.0.113.7"}, "203.0.113.7"},
		"forged prefix, own line":     {ranges, "10.0.0.1:1234", []string{"192.0.2.1", "203.0.113.7"}, "203.0.113.7"},
		"forged proxy address":        {ranges, "10.0.0.1:1234", []string{"192.0.2.1, 10.9.9.9, 203.0.113.7"}, "203.0.113.7"},
		"two proxies":                 {ranges, "10.0.0.1:1234", []string{"192.0.2.1, 203.0.113.7, 10.0.0.2"}, "203.0.113.7"},
		"IPv6":                        {ranges, "[2001:db8:ffff::1]:1234", []string{"192.0.2.1, 2001:db8::7"}, "2001:db8::7"},
		"mapped peer":                 {ranges, "[::ffff:10.0.0.1]:1234", []string{"203.0.113.7"}, "203.0.113.7"},
		"mapped untrusted peer":       {ranges, "[::ffff:203.0.113.7]:1234", []string{"192.0.2.1"}, "203.0.113.7"},
		"mapped client":               {ranges, "10.0.0.1:1234", []string{"::ffff:203.0.113.7"}, "203.0.113.7"},
		"mapped proxy entry":          {ranges, "10.0.0.1:1234", []string{"203.0.113.7, ::ffff:10.0.0.2"}, "203.0.113.7"},
		"mapped range":                {ranges, "172.16.0.1:1234", []string{"203.0.113.7"}, "203.0.113.7"},
		"single address":              {"10.0.0.1", "10.0.0.1:1234", []string{"203.0.113.7"}, "203.0.113.7"},
		"beside a single address":     {"10.0.0.1", "10.0.0.2:1234", []string{"203.0.113.7"}, "10.0.0.2"},
		"malformed":                   {ranges, "10.0.0.1:1234", []string{"nonsense"}, "10.0.0.1"},
		"empty":                       {ranges, "10.0.0.1:1234", []string{""}, "10.0.0.1"},
		"malformed last entry":        {ranges, "10.0.0.1:1234", []string{"192.0.2.1, unknown"}, "10.0.0.1"},
	} {
		t.Run(name, func(t *testing.T) {
			trusted, err := trustedProxies(tt.proxies)
			if err != nil {
				t.Fatal(err)
			}
			var got string
			var logged bytes.Buffer
			h := consoleMiddleware(slog.New(slog.NewTextHandler(&logged, nil)), trusted)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				got = httpmw.ClientIPFrom(r.Context()).String()
			}))
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			r.RemoteAddr = tt.peer
			for _, v := range tt.xff {
				r.Header.Add("X-Forwarded-For", v)
			}
			h.ServeHTTP(httptest.NewRecorder(), r)
			if got != tt.want {
				t.Errorf("client address = %s, want %s", got, tt.want)
			}
			if !strings.Contains(logged.String(), "client_ip="+tt.want+"\n") && !strings.Contains(logged.String(), "client_ip="+tt.want+" ") {
				t.Errorf("access log without the address %s: %s", tt.want, logged.String())
			}
		})
	}
}

// TestServeRefusesBadProxyRange: an invalid range stops serve before it
// opens anything, from the flag and from the environment.
func TestServeRefusesBadProxyRange(t *testing.T) {
	for name, tt := range map[string]struct{ flag, env string }{
		"flag":          {flag: "10.0.0.0/33"},
		"environment":   {env: "proxy.example.com"},
		"one of two":    {flag: "10.0.0.0/8,nonsense"},
		"spaces, not ,": {env: "10.0.0.0/8 192.0.2.0/24"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(EnvTrustedProxies, tt.env)
			db := filepath.Join(t.TempDir(), "wisp.db")
			args := []string{"--db", db}
			if tt.flag != "" {
				args = append(args, "--trusted-proxies", tt.flag)
			}
			err := serveCmd(t.Context(), args, io.Discard)
			if err == nil || !strings.Contains(err.Error(), "--trusted-proxies") {
				t.Fatalf("err = %v, want it to name --trusted-proxies", err)
			}
			if _, err := os.Stat(db); !os.IsNotExist(err) {
				t.Errorf("the database was opened: %v", err)
			}
		})
	}
}
