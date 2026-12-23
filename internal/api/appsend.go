package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/danielgtaylor/huma/v2"

	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/config"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/store"
)

// Sending from the iOS app (docs/ios-app.md, "Sending").

// featureMessages is the name GET /app lists sending and answers under.
const featureMessages = "messages"

// AppSend is a message the app sends. A repeat of its client_id isn't checked
// against this, only a new message is.
type AppSend struct {
	ClientID  string    `json:"client_id" doc:"A random signed 64-bit integer in decimal; a repeat of it gets the first answer again"`
	Chat      int64     `json:"chat,omitempty" default:"1"`
	WrittenAt time.Time `json:"written_at" doc:"When the operator pressed send, by the server's clock"`
	Text      string    `json:"text,omitempty" maxLength:"8000"`
	Format    string    `json:"format,omitempty" enum:"plain,markdown" default:"plain"`
	ReplyTo   int64     `json:"reply_to,omitempty" minimum:"1" maximum:"2147483647" doc:"The row it answers"`
}

// AppSent is the answer to a send, the same for every repeat of it.
type AppSent struct {
	ID       int64  `json:"id"`
	Chat     int64  `json:"chat"`
	At       string `json:"at"`
	ClientID string `json:"client_id"`
}

func appSent(a applog.Accepted) AppSent {
	return AppSent{ID: a.ID, Chat: a.Chat, At: a.At.UTC().Format(appTime), ClientID: strconv.FormatInt(a.ClientID, 10)}
}

// appInvalid is a 422 about one field of the body.
func appInvalid(field, format string, args ...any) error {
	var v apperr.Validation
	v.Add("body."+field, format, args...)
	return fail(v.Err())
}

func registerAppSend(a huma.API, d *Deps) {
	const path = "/app/{operator}/messages"
	type sendIn struct {
		AppOperatorPath
		// Raw, so that a repeat is answered before the rest of it is checked.
		Body json.RawMessage
	}
	type sendOut struct {
		Status int
		Body   AppSent
	}
	schemas := a.OpenAPI().Components.Schemas
	schema := huma.SchemaFromType(schemas, reflect.TypeFor[AppSend]())
	send := op("send-app-message", http.MethodPost, path, "Send a message from the iOS app: 201 once it is stored, 200 for a repeat of its client_id", "App")
	send.DefaultStatus = http.StatusCreated
	huma.Register(a, send, func(ctx context.Context, in *sendIn) (*sendOut, error) {
		if d.AppLog == nil || d.IOSApp == nil {
			return nil, fail(errNoAppLog)
		}
		client, body, err := clientID(in.Body)
		if err != nil {
			return nil, err
		}
		if sent, ok, err := d.AppLog.Sent(ctx, in.Operator, client); err != nil {
			return nil, d.appStoreError(in.Operator, err)
		} else if ok {
			return &sendOut{http.StatusOK, appSent(sent)}, nil
		}
		s, err := checkSend(schemas, schema, client, body)
		if err != nil {
			return nil, err
		}
		// Looked at in the send's transaction, so that a setup change comes
		// before it or after it.
		var refused error
		s.Check = func(ctx context.Context, tx *store.Tx) error {
			refused = nil
			if _, err := config.Get(ctx, tx, setup.KindOperator, in.Operator); errors.Is(err, apperr.ErrNotFound) {
				refused = errNotYours("operator", in.Operator)
				return refused
			} else if err != nil {
				return err
			}
			has, err := setup.HasApp(ctx, tx)
			if err == nil && !has {
				refused = errAppNotSetUp.huma()
				return refused
			}
			return err
		}
		// Two repeats that overlap both get here: the second finds the first.
		sent, repeat, err := d.AppLog.Accept(ctx, in.Operator, s)
		if refused != nil {
			return nil, fail(refused)
		}
		if err != nil {
			return nil, d.appStoreError(in.Operator, err)
		}
		d.IOSApp.Wake(in.Operator)
		if repeat {
			return &sendOut{http.StatusOK, appSent(sent)}, nil
		}
		return &sendOut{http.StatusCreated, appSent(sent)}, nil
	})
	// Described only now, since Huma checks a body against what it finds here
	// when the operation is registered.
	o := a.OpenAPI().Paths[path].Post
	o.RequestBody.Content["application/json"].Schema = schema
	o.Responses["200"] = &huma.Response{Description: "A repeat of the client_id: the first answer again", Content: o.Responses["201"].Content}
}

// clientID reads a send's client id, and its body as JSON.
func clientID(raw json.RawMessage) (int64, map[string]any, error) {
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil || body == nil {
		return 0, nil, fail(apperr.New(apperr.CodeInvalid, "the body must be a JSON object"))
	}
	s, _ := body["client_id"].(string)
	id, ok := applog.ParseClientID(s)
	if !ok {
		return 0, nil, appInvalid("client_id", "a signed 64-bit integer as a decimal string, without + or leading zeros")
	}
	return id, body, nil
}

// checkSend checks a new message.
func checkSend(schemas huma.Registry, schema *huma.Schema, client int64, body map[string]any) (applog.Send, error) {
	for k, v := range body {
		if v == nil {
			delete(body, k) // as if it was left out
		}
	}
	// A text of only white space counts as none, whatever its length.
	if text, ok := body["text"].(string); ok && strings.TrimSpace(text) == "" {
		delete(body, "text")
	}
	var res huma.ValidateResult
	path := huma.NewPathBuffer(nil, 0)
	path.Push("body")
	huma.Validate(schemas, schema, path, huma.ModeWriteToServer, body, &res)
	if len(res.Errors) > 0 {
		return applog.Send{}, huma.NewError(http.StatusUnprocessableEntity, "validation failed", res.Errors...)
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return applog.Send{}, fail(err)
	}
	m := AppSend{Chat: applog.QuickChat, Format: "plain"}
	if err := json.Unmarshal(raw, &m); err != nil {
		return applog.Send{}, fail(apperr.New(apperr.CodeInvalid, "the body has a value of the wrong type"))
	}
	if m.Text == "" {
		return applog.Send{}, appInvalid("text", "a message needs a text")
	}
	if m.Chat != applog.QuickChat {
		return applog.Send{}, appLogError(applog.ErrNoChat)
	}
	// The earlier of the two: a time ahead of the clock counts as now.
	if now := time.Now(); m.WrittenAt.After(now) {
		m.WrittenAt = now
	}
	return applog.Send{ClientID: client, Chat: m.Chat, Written: m.WrittenAt, Text: m.Text, Format: m.Format, ReplyTo: m.ReplyTo}, nil
}

// appStoreError is the answer to a send that couldn't be stored: nothing was,
// so the app repeats it.
func (d *Deps) appStoreError(operator string, err error) error {
	d.Log.Warn("app: store a message", "operator", operator, "err", err)
	if sqlitedb.IsFull(err) {
		return (&appError{status: http.StatusInsufficientStorage, code: "insufficient_storage", detail: "the server's disk is full"}).huma()
	}
	return fail(apperr.New(apperr.CodeUnavailable, "the message couldn't be stored now"))
}
