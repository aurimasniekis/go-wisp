package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/danielgtaylor/huma/v2"

	"github.com/aurimasniekis/go-wisp/internal/appfiles"
	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/config"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/store"
)

// Sending from the iOS app (docs/ios-app.md, "Sending").

// The names GET /app lists sending and answers, files, groups, voice messages,
// rows from other channels and inner rows under.
const (
	featureMessages = "messages"
	featureFiles    = "files"
	featureGroups   = "groups"
	featureVoice    = "voice"
	featureProgress = "progress"
	featureOthers   = "other_channels"
	featureInner    = "inner"
	featureTopics   = "topics"
	featureWorkers  = "workers"
	featureTerminal = "terminal"
)

// AppSend is a message the app sends. A repeat of its client_id isn't checked
// against this, only a new message is.
type AppSend struct {
	ClientID  string    `json:"client_id" doc:"A random signed 64-bit integer in decimal; a repeat of it gets the first answer again"`
	Chat      int64     `json:"chat,omitempty" default:"1"`
	WrittenAt time.Time `json:"written_at" doc:"When the operator pressed send, by the server's clock"`
	Text      string    `json:"text,omitempty" maxLength:"8000"`
	Format    string    `json:"format,omitempty" enum:"plain,markdown" default:"plain"`
	ReplyTo   int64     `json:"reply_to,omitempty" minimum:"1" maximum:"2147483647" doc:"The row it answers"`
	File      string    `json:"file,omitempty" doc:"A file this operator uploaded and no row has yet"`
	// Group needs a File.
	Group *AppSendGroup `json:"group,omitempty"`
}

// AppSendGroup joins the sends of several files into one message.
type AppSendGroup struct {
	Key   string `json:"key" pattern:"^[A-Za-z0-9-]{16,64}$" doc:"Random, and never used for another group"`
	Index int    `json:"index" minimum:"0" maximum:"9" doc:"From 0, below size"`
	Size  int    `json:"size" minimum:"2" maximum:"10"`
}

// AppSent is the answer to a send, the same for every repeat of it.
type AppSent struct {
	ID       int64  `json:"id"`
	Chat     int64  `json:"chat"`
	At       string `json:"at"`
	ClientID string `json:"client_id"`
	// File is left with id, kind, size and gone once retention removed the
	// message.
	File *AppSentFile `json:"file,omitempty"`
}

// AppSentFile is AppFile as a send's answer has it: it differs in what can be
// left out.
type AppSentFile struct {
	ID           string        `json:"id"`
	Kind         string        `json:"kind"`
	Name         string        `json:"name,omitempty"`
	MIME         string        `json:"mime,omitempty"`
	DetectedMIME string        `json:"detected_mime,omitempty"`
	Size         int64         `json:"size"`
	Width        int           `json:"width,omitempty"`
	Height       int           `json:"height,omitempty"`
	Duration     *int64        `json:"duration,omitempty"`
	Waveform     string        `json:"waveform,omitempty"`
	Thumbnail    *AppThumbnail `json:"thumbnail,omitempty"`
	Gone         bool          `json:"gone,omitempty"`
}

func appSent(a applog.Accepted) (AppSent, error) {
	out := AppSent{ID: a.ID, Chat: a.Chat, At: a.At.UTC().Format(appTime), ClientID: strconv.FormatInt(a.ClientID, 10)}
	if a.File == "" {
		return out, nil
	}
	if err := json.Unmarshal([]byte(a.File), &out.File); err != nil {
		return out, fail(fmt.Errorf("app: the stored answer's file: %w", err))
	}
	return out, nil
}

// answer is a send's answer with its status.
func (d *Deps) answer(operator string, status int, a applog.Accepted) (int, AppSent, error) {
	out, err := appSent(a)
	if err != nil {
		d.Log.Warn("app: send", "operator", operator, "err", err)
	}
	return status, out, err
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
			out, err := appSent(sent)
			return &sendOut{http.StatusOK, out}, err
		}
		s, err := checkSend(schemas, schema, client, body)
		if err != nil {
			return nil, err
		}
		if s.File != "" && d.AppFiles == nil {
			return nil, errAppNoFiles.huma()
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
			if err != nil || s.File == "" {
				return err
			}
			// A missing store refuses every new send with a file.
			return d.AppFiles.Missing(ctx)
		}
		// Looked at in the same transaction, after the file's record.
		var lost string
		if s.File != "" {
			s.Intact = func(f applog.File) error {
				lost = ""
				err := d.AppFiles.Intact(in.Operator, f)
				if errors.Is(err, appfiles.ErrGone) {
					lost = f.ID
				}
				if errors.Is(err, appfiles.ErrDamaged) {
					d.Log.Warn("app: a damaged file was to be sent", "operator", in.Operator, "file", f.ID, "err", err)
				}
				return err
			}
			s.Answer = func(f applog.File) (string, error) {
				b, err := json.Marshal(appFile(f))
				return string(b), err
			}
		}
		// Two repeats that overlap both get here: the second finds the first.
		sent, repeat, err := d.AppLog.Accept(ctx, in.Operator, s)
		if refused != nil {
			return nil, fail(refused)
		}
		if lost != "" {
			// The file is marked gone, and every row that shows it is told of.
			if _, f, err := d.AppFiles.Open(ctx, in.Operator, lost); err == nil {
				_ = f.Close()
			}
		}
		if err != nil {
			return nil, d.appSendError(in.Operator, err)
		}
		d.IOSApp.Wake(in.Operator)
		status := http.StatusCreated
		if repeat {
			status = http.StatusOK
		}
		status, out, err := d.answer(in.Operator, status, sent)
		if err != nil {
			return nil, err
		}
		return &sendOut{status, out}, nil
	})
	// Described only now, since Huma checks a body against what it finds here
	// when the operation is registered.
	o := a.OpenAPI().Paths[path].Post
	o.RequestBody.Content["application/json"].Schema = schema
	o.Responses["200"] = &huma.Response{Description: "A repeat of the client_id: the first answer again", Content: o.Responses["201"].Content}
}

// jsonObject reads a body that must be an object.
func jsonObject(raw json.RawMessage) (body map[string]any, err error) {
	if err := json.Unmarshal(raw, &body); err != nil || body == nil {
		return nil, fail(apperr.New(apperr.CodeInvalid, "the body must be a JSON object"))
	}
	return body, nil
}

// clientID reads a send's client id, and its body as JSON.
func clientID(raw json.RawMessage) (int64, map[string]any, error) {
	body, err := jsonObject(raw)
	if err != nil {
		return 0, nil, err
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
	hasFile := m.File != "" // an empty one counts as left out
	switch {
	case m.Text == "" && !hasFile:
		return applog.Send{}, appInvalid("text", "a message needs a text or a file")
	case m.Group != nil && !hasFile:
		return applog.Send{}, appInvalid("group", "a group is of files")
	case m.Group != nil && m.Group.Index >= m.Group.Size:
		return applog.Send{}, appInvalid("group.index", "below size")
	}
	// The earlier of the two: a time ahead of the clock counts as now.
	if now := time.Now(); m.WrittenAt.After(now) {
		m.WrittenAt = now
	}
	s := applog.Send{ClientID: client, Chat: m.Chat, Written: m.WrittenAt, Text: m.Text, Format: m.Format, ReplyTo: m.ReplyTo, File: m.File}
	if s.Text == "" {
		s.Format = "" // without a text it counts for nothing
	}
	if m.Group != nil {
		s.Group = applog.Group{Key: m.Group.Key, Index: m.Group.Index, Size: m.Group.Size}
	}
	return s, nil
}

// appSendError is the answer to a send that stored nothing.
func (d *Deps) appSendError(operator string, err error) error {
	switch {
	case errors.Is(err, applog.ErrNoChat):
		return appLogError(err)
	case errors.Is(err, applog.ErrNoFile):
		return d.appFileError(appfiles.ErrUnknown).huma()
	case errors.Is(err, applog.ErrFileGone), errors.Is(err, appfiles.ErrGone):
		return (&appError{status: http.StatusGone, code: "file_gone",
			detail: "the file waited too long, or the server's clock was set back, and was deleted"}).huma()
	case errors.Is(err, appfiles.ErrDamaged):
		// So that the app uploads it again.
		return (&appError{status: http.StatusGone, code: "file_gone", detail: "the file is damaged on the server"}).huma()
	case errors.Is(err, appfiles.ErrMissing):
		return d.appFileError(err).huma()
	case errors.Is(err, applog.ErrFileTaken):
		return fail(apperr.New(apperr.CodeConflict, "a message has this file"))
	case errors.Is(err, applog.ErrFileVoice):
		return appInvalid("file", "a voice message has no text and is in no group")
	case errors.Is(err, applog.ErrGroupSize):
		return appInvalid("group.size", "the group's other rows have another size")
	case errors.Is(err, applog.ErrGroupChat):
		return appInvalid("chat", "the group's other rows are in another chat")
	case errors.Is(err, applog.ErrGroupIndex):
		return fail(apperr.New(apperr.CodeConflict, "the group's index is taken"))
	}
	return d.appStoreError(operator, err)
}

// appStoreError is the answer to a send that couldn't be stored: nothing was,
// so the app repeats it.
func (d *Deps) appStoreError(operator string, err error) error {
	d.Log.Warn("app: store a message", "operator", operator, "err", err)
	if sqlitedb.IsFull(err) {
		return (&appError{status: http.StatusInsufficientStorage, code: "insufficient_storage", detail: "the server's disk is full"}).huma()
	}
	return fail(apperr.New(apperr.CodeUnavailable, "this couldn't be stored now"))
}
