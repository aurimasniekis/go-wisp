// Package api is the console's HTTP API (docs/console.md, "Server"):
// configuration resources, prompts, secrets, conversations with their items,
// feedback and the change feed, described by OpenAPI. Errors are RFC 9457
// problems; writes take If-Match with the revision the caller last saw.
package api

import (
	"context"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/changefeed"
	"github.com/aurimasniekis/go-x/humakit"
	"github.com/aurimasniekis/go-x/pubsub"
	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/aurimasniekis/go-wisp/internal/appfiles"
	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/attachment"
	"github.com/aurimasniekis/go-wisp/internal/audiostore"
	"github.com/aurimasniekis/go-wisp/internal/auditlog"
	"github.com/aurimasniekis/go-wisp/internal/config"
	"github.com/aurimasniekis/go-wisp/internal/feedback"
	"github.com/aurimasniekis/go-wisp/internal/iosapp"
	"github.com/aurimasniekis/go-wisp/internal/live"
	"github.com/aurimasniekis/go-wisp/internal/mcpcheck"
	"github.com/aurimasniekis/go-wisp/internal/memory"
	"github.com/aurimasniekis/go-wisp/internal/obs"
	"github.com/aurimasniekis/go-wisp/internal/playground"
	"github.com/aurimasniekis/go-wisp/internal/prompts"
	"github.com/aurimasniekis/go-wisp/internal/secrets"
	"github.com/aurimasniekis/go-wisp/internal/signin"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/telegram"
	"github.com/aurimasniekis/go-wisp/internal/voice"
	"github.com/aurimasniekis/go-wisp/internal/webchat"
	"github.com/aurimasniekis/go-wisp/internal/worker"
)

func init() {
	huma.DefaultArrayNullable = false
	humakit.Install()
}

// Prefix is where the API is mounted.
const Prefix = "/api/v1"

// Deps are what the API serves from.
type Deps struct {
	DB      *store.DB
	Config  *config.Store
	Prompts *prompts.Store
	Secrets *secrets.Store // nil without a key-encryption key
	// SecretFiles are the secrets the deployment keeps as files.
	SecretFiles secrets.Files
	Feedback    *feedback.Store
	// Playground runs operators' assistants for the playground page; nil
	// turns it off.
	Playground *playground.Manager
	// Memory keeps the operators' memory (docs/memory.md); nil turns the
	// memory pages off.
	Memory  *memory.Service
	Bus     *pubsub.Bus[changefeed.Change]
	Log     *slog.Logger
	Version string
	// SignIn authenticates every request (a session or an API token); nil
	// refuses them all.
	SignIn *signin.Service
	// Kinds are the configuration kinds the API serves.
	Kinds []string
	// Voice, Lines and Audio serve voice and stored audio; nil turns them off.
	Voice *voice.Holder
	// LineWriter writes stock voice lines; nil uses claude -p with
	// voice.DefaultWriterModel and wisp's own environment and login (serve
	// sets one with the configured credential).
	LineWriter voice.Writer
	Lines      *voice.Lines
	Audio      *audiostore.Store
	Health     *obs.Health
	// Workers are the brain's workers; nil turns them off.
	Workers *worker.Manager
	// Telegram is the Telegram gateway; nil turns its endpoints off.
	Telegram *telegram.Service
	// Live is the live assistants, for the brain page; nil shows none.
	Live *live.Manager
	// Chats are the web chat and API gateways of the live assistants, by
	// the source they write as (web_chat, api); none turns the chat off.
	Chats map[string]*webchat.Gateway
	// Audit is the audit log; nil records nothing and turns its endpoints off.
	Audit *auditlog.Log
	// AppLog is the iOS app's log; nil turns the routes that use it off.
	AppLog *applog.Log
	// IOSApp gives the app's messages to the live assistants; nil takes none.
	IOSApp *iosapp.Gateway
	// Attachments are the files operators sent; nil serves none.
	Attachments *attachment.Store
	// AppFiles are the iOS app's files; nil turns their routes off.
	AppFiles *appfiles.Files
	// AppUploadIdle is how long an app's upload may go without a byte; zero
	// is a minute (tests set less).
	AppUploadIdle time.Duration
	// MCP checks the MCP servers; nil turns its endpoints off.
	MCP *mcpcheck.Checker

	// appStreams counts the iOS app's open event streams, and appTerminals its
	// terminal streams. appReads bounds the reads of recordings for them.
	appStreams, appTerminals appStreams
	appReads                 recordingReads
	// accessing runs before the caller's access is read (tests).
	accessing func()
	// revoking sees the context an unlink ends the sessions with (tests).
	revoking func(context.Context)
}

// Config is the OpenAPI description's configuration.
func Config(version string) huma.Config {
	c := huma.DefaultConfig("Wisp API", version)
	c.Servers = []*huma.Server{{URL: Prefix}}
	c.DocsPath = ""
	c.OpenAPIPath = "/openapi"
	c.Info.Description = "The Wisp console's API. Clients send an API token (`Authorization: Bearer wisp_at_…`); " +
		"the console sends its session cookie and an X-CSRF-Token (sign-in is under /auth). " +
		"Writes take If-Match with the revision the client last saw (the ETag of a read)."
	c.Components.SecuritySchemes = map[string]*huma.SecurityScheme{"bearer": {Type: "http", Scheme: "bearer"},
		"session": {Type: "apiKey", In: "cookie", Name: "wisp_session"}}
	c.Security = []map[string][]string{{"bearer": {}}, {"session": {}}}
	c.Components.Schemas = huma.NewMapRegistry("#/components/schemas/", humakit.NewSchemaNamer("github.com/aurimasniekis/go-wisp/internal/api"))
	return c
}

// Handler returns the API with its authentication, for mounting at Prefix.
func Handler(d *Deps) (http.Handler, huma.API) {
	if d.Log == nil {
		d.Log = slog.New(slog.DiscardHandler)
	}
	mux, a := routes(d)
	return d.appUploadProgress(d.Authenticate(d.scoped(d.admitUploads(routeTimes(mux))))), a
}

// routes is the API without its authentication.
func routes(d *Deps) (*http.ServeMux, huma.API) {
	mux := http.NewServeMux()
	a := humago.NewWithPrefix(mux, Prefix, Config(d.Version))
	a.UseMiddleware(d.auditWrites)
	register(a, d)
	mux.Handle("GET "+Prefix+"/watch", changefeed.Handler(d.DB.Read(), d.Bus))
	mux.HandleFunc("GET "+Prefix+"/playground/{operator}/events", d.playgroundEvents)
	mux.HandleFunc("GET "+Prefix+"/chat/{operator}/stream", d.chatStream)
	mux.HandleFunc("GET "+Prefix+"/attachments/{operator}/{id}", d.attachment)
	mux.HandleFunc(appUploadPattern, d.appUpload)
	mux.HandleFunc(appDownloadPattern, d.appDownload)
	mux.HandleFunc("GET "+Prefix+"/audio/{id}", d.audio)
	mux.HandleFunc("GET "+Prefix+"/workers/{id}/recording/stream", d.workerStream)
	mux.HandleFunc("GET "+Prefix+"/workers/{id}/recording/asciicast", d.workerAsciicast)
	return mux, a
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
	registerOldData(a, d)
	registerPrompts(a, d)
	registerSecrets(a, d)
	registerConversations(a, d)
	registerFeedback(a, d)
	registerPlayground(a, d)
	registerAccounts(a, d)
	registerVoice(a, d)
	registerWorkers(a, d)
	registerTelegram(a, d)
	registerBrain(a, d)
	registerAudit(a, d)
	registerChat(a, d)
	registerAttachments(a, d)
	registerMCP(a, d)
	registerMemory(a, d)
	registerApp(a, d)
	registerAppLog(a, d)
	registerAppTopics(a, d)
	registerAppSend(a, d)
	registerAppStream(a, d)
	registerAppTerminal(a, d)
	registerAppFiles(a, d)
}

// --- authentication ---

// Actor returns who is calling: the account's username, with " (token)" for
// an API token.
func Actor(ctx context.Context) string { return signin.Actor(ctx) }

// errNoSignIn refuses every request of a server without sign-in.
var errNoSignIn = apperr.New(apperr.CodeUnavailable, "sign-in is not set up")

// Authenticate lets in requests with a session or an API token whose
// principal holds the area's permission (signin.AreaPermission).
func (d *Deps) Authenticate(next http.Handler) http.Handler {
	if d.SignIn == nil {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { writeProblem(w, r, errNoSignIn) })
	}
	return d.SignIn.Guard(signin.AreaPermission(Prefix))(next)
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
