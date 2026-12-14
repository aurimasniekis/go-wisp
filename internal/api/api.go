// Package api is the console's HTTP API (docs/console.md, "Server"):
// configuration resources, prompts, secrets, conversations with their items,
// feedback and the change feed, described by OpenAPI. Errors are RFC 9457
// problems; writes take If-Match with the revision the caller last saw.
package api

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/changefeed"
	"github.com/aurimasniekis/go-x/humakit"
	"github.com/aurimasniekis/go-x/pubsub"
	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/aurimasniekis/go-wisp/internal/config"
	"github.com/aurimasniekis/go-wisp/internal/feedback"
	"github.com/aurimasniekis/go-wisp/internal/playground"
	"github.com/aurimasniekis/go-wisp/internal/prompts"
	"github.com/aurimasniekis/go-wisp/internal/secrets"
	"github.com/aurimasniekis/go-wisp/internal/store"
)

func init() {
	huma.DefaultArrayNullable = false
	humakit.Install()
}

// Prefix is where the API is mounted.
const Prefix = "/api/v1"

// Deps are what the API serves from.
type Deps struct {
	DB       *store.DB
	Config   *config.Store
	Prompts  *prompts.Store
	Secrets  *secrets.Store // nil without a key-encryption key
	Feedback *feedback.Store
	// Playground runs operators' assistants for the playground page; nil
	// turns it off.
	Playground *playground.Manager
	Bus        *pubsub.Bus[changefeed.Change]
	Log        *slog.Logger
	Version    string
	// Token is the API token clients send as a bearer token; empty refuses
	// every request that Dev does not let in.
	Token string
	// Dev lets requests from the loopback interface in without a token, as
	// the built-in "dev" account.
	Dev bool
	// Kinds are the configuration kinds the API serves.
	Kinds []string
}

// Config is the OpenAPI description's configuration.
func Config(version string) huma.Config {
	c := huma.DefaultConfig("Wisp API", version)
	c.Servers = []*huma.Server{{URL: Prefix}}
	c.DocsPath = ""
	c.OpenAPIPath = "/openapi"
	c.Info.Description = "The Wisp console's API. Clients send an API token (`Authorization: Bearer …`). " +
		"Writes take If-Match with the revision the client last saw (the ETag of a read)."
	c.Components.SecuritySchemes = map[string]*huma.SecurityScheme{"bearer": {Type: "http", Scheme: "bearer"}}
	c.Security = []map[string][]string{{"bearer": {}}}
	c.Components.Schemas = huma.NewMapRegistry("#/components/schemas/", humakit.NewSchemaNamer("github.com/aurimasniekis/go-wisp/internal/api"))
	return c
}

// Handler returns the API with its authentication, for mounting at Prefix.
func Handler(d *Deps) (http.Handler, huma.API) {
	mux := http.NewServeMux()
	a := humago.NewWithPrefix(mux, Prefix, Config(d.Version))
	register(a, d)
	mux.Handle("GET "+Prefix+"/watch", changefeed.Handler(d.DB.Read(), d.Bus))
	mux.HandleFunc("GET "+Prefix+"/playground/{operator}/events", d.playgroundEvents)
	return d.Authenticate(mux), a
}

// Describe returns the API's OpenAPI description without serving it.
func Describe(version string) huma.API {
	mux := http.NewServeMux()
	a := humago.NewWithPrefix(mux, Prefix, Config(version))
	register(a, &Deps{})
	return a
}

func register(a huma.API, d *Deps) {
	registerSystem(a, d)
	registerConfig(a, d)
	registerPrompts(a, d)
	registerSecrets(a, d)
	registerConversations(a, d)
	registerFeedback(a, d)
	registerPlayground(a, d)
}

// --- authentication ---

type actorKey struct{}

// Actor returns who is calling: "token" or "dev".
func Actor(ctx context.Context) string {
	a, _ := ctx.Value(actorKey{}).(string)
	return a
}

// Authenticate lets in requests with the API token, or from this machine in
// dev mode, and records who is calling (Actor).
func (d *Deps) Authenticate(next http.Handler) http.Handler {
	want := sha256.Sum256([]byte(d.Token))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actor := ""
		if tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok && d.Token != "" {
			got := sha256.Sum256([]byte(tok))
			if subtle.ConstantTimeCompare(got[:], want[:]) == 1 {
				actor = "token"
			}
		} else if d.Dev && loopback(r) && sameSite(r) {
			actor = "dev"
		}
		if actor == "" {
			writeProblem(w, r, apperr.New(apperr.CodeUnauthenticated, "send an API token"))
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), actorKey{}, actor)))
	})
}

func loopback(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// sameSite refuses cross-site writes from a browser: another page on the
// machine must not drive the dev account.
func sameSite(r *http.Request) bool {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}
	s := r.Header.Get("Sec-Fetch-Site")
	return s == "" || s == "same-origin" || s == "none"
}

func writeProblem(w http.ResponseWriter, r *http.Request, err error) {
	_ = (&apperr.ProblemWriter{}).Write(w, r, err)
}

// --- helpers ---

// fail turns an error into a problem.
func fail(err error) error {
	if err == nil {
		return nil
	}
	return humakit.Problem(err)
}

// etag is a revision as an entity tag.
func etag(rev int64) string { return `"` + strconv.FormatInt(rev, 10) + `"` }

// revision reads an If-Match header: 0 when absent.
func revision(h string) (int64, error) {
	h = strings.TrimSpace(h)
	if h == "" {
		return 0, nil
	}
	h = strings.Trim(strings.TrimPrefix(h, "W/"), `"`)
	n, err := strconv.ParseInt(h, 10, 64)
	if err != nil || n <= 0 {
		return 0, humakit.Problem(apperr.New(apperr.CodeInvalid, "If-Match: use the ETag of a read, such as \"3\""))
	}
	return n, nil
}

// requireRevision reads an If-Match header that must be there.
func requireRevision(h string) (int64, error) {
	n, err := revision(h)
	if err == nil && n == 0 {
		err = humakit.Problem(apperr.New(apperr.CodePreconditionRequired, "send If-Match with the revision you read"))
	}
	return n, err
}

var errNoSecrets = apperr.New(apperr.CodeUnavailable, "secrets are off: start wisp serve with a key-encryption key (WISP_KEK_FILE or WISP_KEK)")
