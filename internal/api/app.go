package api

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/auth/webapi"
	"github.com/danielgtaylor/huma/v2"

	"github.com/aurimasniekis/go-wisp/internal/accounts"
	"github.com/aurimasniekis/go-wisp/internal/appfiles"
	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/internal/trace"
	"github.com/aurimasniekis/go-wisp/internal/voice"
)

// The iOS app's routes under /app (docs/ios-app.md). This file holds GET /app,
// the app's operator scoping and the server's id for the app; applog.go holds
// the routes that read the log, appstream.go the event stream, appsend.go
// the one that sends and apptopics.go those that change topics. The rest comes with the parts listed under
// "Building it".

// appContract is the version of the app's contract. It rises only with an
// incompatible change (docs/ios-app.md, "Versions").
const appContract = 1

// appServerIDKey is the meta key that keeps the server's id for the app.
const appServerIDKey = "app.server_id"

// appTime is the layout of the app's times: RFC 3339 in UTC with milliseconds.
const appTime = "2006-01-02T15:04:05.000Z"

// appLimits are the app's limits (docs/ios-app.md, "Limits"). The app takes
// them from GET /app.
var appLimits = AppLimits{
	FileBytes:    appfiles.MaxBytes,
	GroupFiles:   10,
	TextChars:    8000,
	VoiceSeconds: appfiles.VoiceSeconds,
	UnsentFiles:  appfiles.UnsentFiles,
	UnsentBytes:  appfiles.UnsentBytes,
	UnsentDays:   int(appfiles.UnsentFor / (24 * time.Hour)),
	Streams:      16,
	Terminals:    4,
	Topics:       applog.MaxTopics,
	TopicsAll:    applog.MaxTopicsAll,
	TitleChars:   applog.TitleChars,
}

// AppInfo is GET /app: what this server can do for the iOS app, who is asking
// and which operators they may use.
type AppInfo struct {
	Contract   int           `json:"contract" doc:"The contract's version"`
	Features   []string      `json:"features" doc:"What this server has beyond the base: a name is listed only when its feature is there"`
	Server     AppServer     `json:"server"`
	Account    AppAccount    `json:"account"`
	Credential AppCredential `json:"credential"`
	Operators  []AppOperator `json:"operators" doc:"The operators the account may use, as the setup has them"`
	Limits     AppLimits     `json:"limits"`
}

// AppServer identifies the server. ID stays with the database, not the address.
type AppServer struct {
	ID      string `json:"id"`
	Version string `json:"version"`
	Time    string `json:"time"`
}

// AppAccount is the account the request is signed in as.
type AppAccount struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	DisplayName string `json:"display_name"`
	Role        string `json:"role" doc:"admin or operator"`
}

// AppCredential is what the request was signed with. ExpiresAt is left out
// when the credential doesn't expire.
type AppCredential struct {
	Kind      string `json:"kind" doc:"token for an API token, session for a browser session"`
	ExpiresAt string `json:"expires_at,omitempty"`
}

// AppOperator is an operator the app may use.
type AppOperator struct {
	ID        string       `json:"id"`
	Name      string       `json:"name"`
	Assistant AppAssistant `json:"assistant"`
	Problems  []string     `json:"problems" doc:"not_set_up or files_missing while they last; often empty"`
}

// AppAssistant is the persona the operator talks to.
type AppAssistant struct {
	Name string `json:"name"`
}

// AppLimits are the app's limits.
type AppLimits struct {
	FileBytes    int64 `json:"file_bytes"`
	GroupFiles   int   `json:"group_files"`
	TextChars    int   `json:"text_chars"`
	VoiceSeconds int   `json:"voice_seconds"`
	UnsentFiles  int   `json:"unsent_files"`
	UnsentBytes  int64 `json:"unsent_bytes"`
	UnsentDays   int   `json:"unsent_days"`
	Streams      int   `json:"streams"`
	Terminals    int   `json:"terminals" doc:"Open terminal streams per operator, apart from streams"`
	Topics       int   `json:"topics" doc:"Topics that aren't archived; one more archives the one left alone for longest"`
	TopicsAll    int   `json:"topics_all" doc:"With the archived ones"`
	TitleChars   int   `json:"title_chars" doc:"Unicode code points of a topic's title"`
}

func registerApp(a huma.API, d *Deps) {
	huma.Register(a, op("get-app", http.MethodGet, "/app", "The iOS app's contract: the caller, its operators and limits", "App"),
		func(ctx context.Context, _ *struct{}) (*body[AppInfo], error) {
			info, err := d.appInfo(ctx)
			return &body[AppInfo]{info}, fail(err)
		})
}

// appInfo is GET /app's answer.
func (d *Deps) appInfo(ctx context.Context) (AppInfo, error) {
	p, ok := webapi.PrincipalFrom(ctx)
	if !ok {
		return AppInfo{}, apperr.New(apperr.CodeUnauthenticated, "sign in or send an API token")
	}
	acc, err := d.access(ctx)
	if err != nil {
		return AppInfo{}, err
	}
	sd, ops, err := d.listedOperators(ctx, acc)
	if err != nil {
		return AppInfo{}, err
	}
	info := AppInfo{Contract: appContract, Features: []string{}, Operators: []AppOperator{}, Limits: appLimits}
	if d.IOSApp != nil {
		info.Features = append(info.Features, featureMessages)
		if d.AppFiles != nil {
			info.Features = append(info.Features, featureFiles, featureGroups)
			if d.appHears(sd.Catalog) {
				info.Features = append(info.Features, featureVoice)
			}
		}
		info.Features = append(info.Features, featureProgress, featureOthers, featureInner, featureTopics)
		if d.Workers != nil {
			info.Features = append(info.Features, featureWorkers, featureTerminal)
		}
	}
	problems := []string{}
	if s, ok := sd.Catalog.Source(front.SourceApp); !ok || s.Channel != front.ChannelApp {
		problems = append(problems, errAppNotSetUp.code)
	}
	if d.AppFiles != nil {
		switch err := d.AppFiles.Present(ctx); {
		case errors.Is(err, appfiles.ErrMissing):
			problems = append(problems, "files_missing")
		case err != nil:
			d.Log.Warn("app: files", "err", err)
		}
	}
	for _, o := range ops {
		_, pe, _, err := sd.For(o.ID)
		if err != nil {
			d.Log.Warn("app: operator", "operator", o.ID, "err", err)
			return AppInfo{}, apperr.New(apperr.CodeUnavailable, "the setup can't be read")
		}
		info.Operators = append(info.Operators, AppOperator{ID: o.ID, Name: o.Name, Assistant: AppAssistant{Name: pe.Name}, Problems: problems})
	}
	role := "operator"
	if acc.All {
		role = "admin"
	}
	info.Account = AppAccount{ID: p.UserID, Name: p.Username, DisplayName: p.DisplayName, Role: role}
	info.Credential = AppCredential{Kind: "session"}
	if p.FromToken() {
		info.Credential.Kind = "token"
		exp, err := d.SignIn.TokenExpiry(ctx, p.TokenID)
		if err != nil {
			return AppInfo{}, fail(err)
		}
		if !exp.IsZero() {
			info.Credential.ExpiresAt = exp.UTC().Format(appTime)
		}
	}
	id, err := readAppServerID(ctx, d.DB)
	if err != nil {
		return AppInfo{}, fail(err)
	}
	info.Server = AppServer{ID: id, Version: d.Version, Time: time.Now().UTC().Format(appTime)}
	return info, nil
}

// appHears says whether the app can send voice messages: the setup has the
// source for them and speech to text is set up. A provider that fails just now
// doesn't take the feature away.
func (d *Deps) appHears(c front.Catalog) bool {
	s, ok := c.Source(front.SourceAppVoice)
	v := d.Voice.Get()
	if !ok || s.Channel != front.ChannelApp || v == nil {
		return false
	}
	state := v.Status().STT.State
	return state != voice.StateOff && state != voice.StateUnavailable
}

// EnsureAppServerID makes the server's id for the app, unless the database has
// one. `wisp serve` calls it when it starts, so that GET /app only reads. The
// database keeps the id, so a restart, an upgrade or a restored backup keeps
// it. Calls that race keep the first id.
func EnsureAppServerID(ctx context.Context, db *store.DB) error {
	// Read first: a start with the id in place takes no write lock, so another
	// process that holds it can't stop Wisp from starting.
	if _, err := readAppServerID(ctx, db); !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	_, err := db.Write().ExecContext(ctx, `INSERT INTO meta (key, value, updated_at) VALUES (?, ?, ?) ON CONFLICT (key) DO NOTHING`,
		appServerIDKey, "s-"+strings.ToLower(trace.NewID(time.Now())), time.Now().UnixMicro())
	if err != nil {
		return fmt.Errorf("app: server id: %w", err)
	}
	return nil
}

func readAppServerID(ctx context.Context, db *store.DB) (string, error) {
	var id string
	err := db.Read().QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, appServerIDKey).Scan(&id)
	if err != nil {
		return "", fmt.Errorf("app: server id: %w", err)
	}
	return id, nil
}

// listedOperators returns the setup and the operators of it that the access
// covers. An operator the setup no longer has is left out, even when the
// account is still linked to it. A setup that can't be read is a 503, never an
// empty list (docs/ios-app.md, "Operators").
func (d *Deps) listedOperators(ctx context.Context, acc accounts.Access) (setup.Data, []persona.Operator, error) {
	sd, err := setup.Load(ctx, d.DB)
	if err != nil {
		d.Log.Warn("app: setup", "err", err)
		return sd, nil, apperr.New(apperr.CodeUnavailable, "the setup can't be read")
	}
	var out []persona.Operator
	for _, o := range sd.Operators {
		if acc.Sees(o.ID) {
			out = append(out, o)
		}
	}
	return sd, out, nil
}

// appOperatorListed refuses an app route for an operator the app can't use:
// the account isn't linked to it, or the setup doesn't have it. Both are 404,
// as for an operator that doesn't exist.
func (d *Deps) appOperatorListed(ctx context.Context, acc accounts.Access, operator string) error {
	_, ops, err := d.listedOperators(ctx, acc)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(ops, func(o persona.Operator) bool { return o.ID == operator }) {
		return errNotYours("operator", operator)
	}
	return nil
}
