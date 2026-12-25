package signin

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/auditchain"
	"github.com/aurimasniekis/go-x/httpmw"

	"github.com/aurimasniekis/go-wisp/internal/auditlog"
)

// TestClientAddress: throttling, sessions and the audit log use the address
// httpmw.Resolver found, and the peer's when no proxy is trusted.
func TestClientAddress(t *testing.T) {
	const proxy = "10.0.0.1:1234"
	s := newService(t, &SSO{}, nil)
	ctx := t.Context()
	log, err := auditlog.Open(ctx, s.cfg.DB, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	s.cfg.Audit = log.Recorder()
	if err := s.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	hash, err := s.Hasher.Hash(ctx, "correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Accounts.Create(ctx, "sam", "Sam", hash); err != nil {
		t.Fatal(err)
	}
	if err := s.Grants(ctx); err != nil {
		t.Fatal(err)
	}
	behind := httpmw.Resolver{Trusted: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}}.Middleware(s.Handler())

	do := func(h http.Handler, method, path, peer, xff, body string, cookies []*http.Cookie) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "https://wisp.example.com/api/v1/auth"+path, strings.NewReader(body))
		r.RemoteAddr = peer
		r.Header.Set("Origin", "https://wisp.example.com")
		r.Header.Set("Content-Type", "application/json")
		if xff != "" {
			r.Header.Set("X-Forwarded-For", xff)
		}
		for _, c := range cookies {
			r.AddCookie(c)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	// guess fails sign-ins, each for another name (so only the network's
	// throttle counts them), until one is refused.
	guess := func(h http.Handler, peer string, xff func(i int) string) {
		t.Helper()
		for i := range 50 {
			body := `{"username":"nobody` + strings.Repeat("x", i) + `","password":"wrong password"}`
			switch w := do(h, http.MethodPost, "/login", peer, xff(i), body, nil); w.Code {
			case http.StatusTooManyRequests:
				return
			case http.StatusUnauthorized:
			default:
				t.Fatalf("guess: %d %s", w.Code, w.Body)
			}
		}
		t.Fatal("never throttled")
	}
	const login = `{"username":"sam","password":"correct horse battery"}`

	// One client behind the proxy, forging a new prefix each time, is
	// throttled; another behind the same proxy is not.
	guess(behind, proxy, func(i int) string { return netip.AddrFrom4([4]byte{192, 0, 2, byte(i)}).String() + ", 203.0.113.7" })
	if w := do(behind, http.MethodPost, "/login", proxy, "203.0.113.7", login, nil); w.Code != http.StatusTooManyRequests {
		t.Errorf("the throttled client: %d %s", w.Code, w.Body)
	}
	w := do(behind, http.MethodPost, "/login", proxy, "192.0.2.200, 203.0.113.8", login, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("another client behind the proxy: %d %s", w.Code, w.Body)
	}
	if list := do(behind, http.MethodGet, "/sessions", proxy, "203.0.113.8", "", w.Result().Cookies()); !strings.Contains(list.Body.String(), `"203.0.113.8"`) {
		t.Errorf("sessions without the client's address: %d %s", list.Code, list.Body)
	}
	recs, err := log.Chain.Query(ctx, auditchain.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, r := range recs {
		seen[r.Event.Meta.IP.String()] = true
	}
	if len(seen) != 2 || !seen["203.0.113.7"] || !seen["203.0.113.8"] {
		t.Errorf("audit addresses: %v", seen)
	}

	// From a peer that is not a proxy, the header changes nothing, with the
	// middleware or without it.
	for name, h := range map[string]http.Handler{"untrusted peer": behind, "no middleware": s.Handler()} {
		peer := "198.51.100.1:1234"
		if name == "no middleware" {
			peer = "198.51.100.2:1234"
		}
		t.Run(name, func(t *testing.T) {
			guess(h, peer, func(i int) string { return netip.AddrFrom4([4]byte{192, 0, 2, byte(i)}).String() })
			if w := do(h, http.MethodPost, "/login", peer, "203.0.113.9", login, nil); w.Code != http.StatusTooManyRequests {
				t.Errorf("a new header: %d %s", w.Code, w.Body)
			}
		})
	}
}
