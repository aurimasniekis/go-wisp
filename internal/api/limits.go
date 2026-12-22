package api

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/aurimasniekis/go-x/httpmw"
	"github.com/danielgtaylor/huma/v2"

	"github.com/aurimasniekis/go-wisp/internal/attachment"
)

// limits are what a route gets beyond what every request gets: the server's
// body limit and its read and write timeouts. A zero field keeps the usual.
type limits struct {
	body int64
	// read and write are the times for the request's body and for the whole
	// answer, both counted from the request's headers.
	read, write time.Duration
	// tooLarge is what a request whose length is over body is told.
	tooLarge string
}

var (
	// uploadLimits take a whole attachment from a slow line: 20 MiB in ten
	// minutes is 35 KB/s. The answer comes after the body.
	uploadLimits = limits{body: attachment.MaxSize + 1<<20, read: 10 * time.Minute, write: 11 * time.Minute,
		tooLarge: "the file is too large: the most is " + attachment.HumanSize(attachment.MaxSize)}
	// downloadLimits let a file or a recording reach a slow client.
	downloadLimits = limits{write: 10 * time.Minute}
)

// routeLimits are the routes with limits of their own, by their ServeMux
// pattern. A route that takes a large body is added here, and its operation
// is registered through limited.
var routeLimits = map[string]limits{
	"POST " + Prefix + "/attachments/{operator}":          uploadLimits,
	"GET " + Prefix + "/attachments/{operator}/{id}":      downloadLimits,
	"GET " + Prefix + "/audio/{id}":                       downloadLimits,
	"GET " + Prefix + "/workers/{id}/recording/asciicast": downloadLimits,
}

// routePatterns finds the pattern of routeLimits a request matches, before
// the request reaches the API's own mux.
var routePatterns = func() *http.ServeMux {
	mux := http.NewServeMux()
	for p := range routeLimits {
		mux.Handle(p, http.NotFoundHandler())
	}
	return mux
}()

func limitsFor(r *http.Request) (string, limits) {
	_, pattern := routePatterns.Handler(r)
	return pattern, routeLimits[pattern]
}

// limited gives an operation its route's limits: Huma has a body limit and a
// read time of its own (1 MiB and 5 s).
func limited(o huma.Operation) huma.Operation {
	l := routeLimits[o.Method+" "+Prefix+o.Path]
	o.MaxBodyBytes, o.BodyReadTimeout = l.body, l.read
	return o
}

// LimitBodies caps every request's body at usual bytes, except on the routes
// with a limit of their own. It goes around the whole server.
func LimitBodies(usual int64) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		def := httpmw.LimitBody(usual, httpmw.Problem)(next)
		own := map[string]http.Handler{}
		for p, l := range routeLimits {
			if l.body > 0 {
				own[p] = httpmw.LimitBody(l.body, tooLarge(l.tooLarge))(next)
			}
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			pattern, _ := limitsFor(r)
			if h, ok := own[pattern]; ok {
				h.ServeHTTP(w, r)
				return
			}
			def.ServeHTTP(w, r)
		})
	}
}

// tooLarge answers 413 with what the limit is.
func tooLarge(detail string) httpmw.ErrorFunc {
	return func(w http.ResponseWriter, _ *http.Request, status int) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(huma.ErrorModel{Title: http.StatusText(status), Status: status, Detail: detail})
	}
}

// routeTimes replaces the server's read and write timeouts on the routes
// with times of their own. It goes inside authentication, so only a signed-in
// caller can hold a connection for longer.
func routeTimes(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, l := limitsFor(r)
		rc := http.NewResponseController(w)
		// An error means the writer has no deadlines, as in a recorder.
		if l.read > 0 {
			_ = rc.SetReadDeadline(time.Now().Add(l.read))
		}
		if l.write > 0 {
			_ = rc.SetWriteDeadline(time.Now().Add(l.write))
		}
		next.ServeHTTP(w, r)
		// net/http removes a multipart form's temporary files only from the
		// request it made itself, and the middleware hands on copies of it.
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
	})
}
