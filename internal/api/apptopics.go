package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/danielgtaylor/huma/v2"

	"github.com/aurimasniekis/go-wisp/internal/applog"
)

// The app's routes that make and change topics (docs/ios-app.md, "Changing
// topics").

// AppTopic is what a topic has besides its read state.
type AppTopic struct {
	Rev       int64  `json:"rev" doc:"Of this object: the higher one is right"`
	Title     string `json:"title,omitempty" doc:"Absent while it has none"`
	NamedBy   string `json:"named_by" doc:"operator or server"`
	Small     bool   `json:"small" doc:"The one topic for small things"`
	Archived  bool   `json:"archived"`
	CreatedAt string `json:"created_at"`
}

// appTopic is a chat's topic, nil for the Quick Chat and for a deleted one.
func appTopic(c applog.Chat) *AppTopic {
	if c.Kind != applog.ChatTopic || c.Topic.Deleted {
		return nil
	}
	return &AppTopic{Rev: c.Topic.Rev, Title: c.Topic.Title, NamedBy: c.Topic.NamedBy, Small: c.Topic.Small, Archived: c.Topic.Archived,
		CreatedAt: c.Topic.CreatedAt.UTC().Format(appTime)}
}

// AppTopicChat is a topic without its rows.
type AppTopicChat struct {
	ID        int64     `json:"id"`
	Kind      string    `json:"kind" doc:"topic"`
	Topic     *AppTopic `json:"topic"`
	Rev       int64     `json:"rev" doc:"Of read_up_to, taken_up_to and unread"`
	ReadUpTo  int64     `json:"read_up_to"`
	TakenUpTo int64     `json:"taken_up_to"`
	Unread    int       `json:"unread"`
}

func appTopicChat(c applog.Chat) AppTopicChat {
	return AppTopicChat{ID: c.ID, Kind: c.Kind, Topic: appTopic(c), Rev: c.Rev, ReadUpTo: c.ReadUpTo, TakenUpTo: c.TakenUpTo, Unread: c.Unread}
}

// AppNewTopic makes a topic.
type AppNewTopic struct {
	ClientID string  `json:"client_id" doc:"A random signed 64-bit integer in decimal; a repeat of it gets the topic it made"`
	Title    *string `json:"title,omitempty" doc:"1 to 80 code points on one line, without control characters"`
	Row      int64   `json:"row,omitempty" minimum:"1" maximum:"2147483647" doc:"A row among the small things: its whole talk becomes the topic"`
}

// AppTopicChange changes a topic: what is left out stays.
type AppTopicChange struct {
	Title    *string `json:"title,omitempty" doc:"1 to 80 code points on one line, without control characters"`
	Archived *bool   `json:"archived,omitempty"`
}

// breaksTitle says whether a title can't have r: a control character, or the
// line or paragraph separator.
func breaksTitle(r rune) bool { return unicode.IsControl(r) || r == 0x2028 || r == 0x2029 }

// checkTitle trims a title and says whether it can be one.
func checkTitle(title *string) error {
	if title == nil {
		return nil
	}
	*title = strings.TrimSpace(*title)
	if n := utf8.RuneCountInString(*title); n < 1 || n > applog.TitleChars || strings.ContainsFunc(*title, breaksTitle) {
		return appInvalid("title", "1 to %d characters on one line, without control characters", applog.TitleChars)
	}
	return nil
}

// topicBody reads a body of these routes, in which null counts as left out.
func topicBody(schemas huma.Registry, schema *huma.Schema, body map[string]any, into any) error {
	for k, v := range body {
		if v == nil {
			delete(body, k)
		}
	}
	var res huma.ValidateResult
	path := huma.NewPathBuffer(nil, 0)
	path.Push("body")
	huma.Validate(schemas, schema, path, huma.ModeWriteToServer, body, &res)
	if len(res.Errors) > 0 {
		return huma.NewError(http.StatusUnprocessableEntity, "validation failed", res.Errors...)
	}
	raw, err := json.Marshal(body)
	if err == nil {
		err = json.Unmarshal(raw, into)
	}
	return fail(err)
}

func registerAppTopics(a huma.API, d *Deps) {
	const chats, chat = "/app/{operator}/chats", "/app/{operator}/chats/{chat}"
	type newIn struct {
		AppOperatorPath
		Body json.RawMessage
	}
	type newOut struct {
		Status int
		Body   AppTopicChat
	}
	schemas := a.OpenAPI().Components.Schemas
	newSchema := huma.SchemaFromType(schemas, reflect.TypeFor[AppNewTopic]())
	changeSchema := huma.SchemaFromType(schemas, reflect.TypeFor[AppTopicChange]())
	create := op("create-app-chat", http.MethodPost, chats, "Make a topic: 201, or 200 with the topic for a repeat of its client_id", "App")
	create.DefaultStatus = http.StatusCreated
	huma.Register(a, create, func(ctx context.Context, in *newIn) (*newOut, error) {
		if d.AppLog == nil {
			return nil, fail(errNoAppLog)
		}
		client, body, err := clientID(in.Body)
		if err != nil {
			return nil, err
		}
		var m AppNewTopic
		if err := topicBody(schemas, newSchema, body, &m); err != nil {
			return nil, err
		}
		if err := checkTitle(m.Title); err != nil {
			return nil, err
		}
		title := ""
		if m.Title != nil {
			title = *m.Title
		}
		c, repeat, err := d.AppLog.CreateTopic(ctx, in.Operator, client, title, m.Row, func(ctx context.Context, notes []string) (bool, error) {
			if d.IOSApp == nil {
				return false, nil
			}
			return d.IOSApp.Asks(ctx, in.Operator, notes)
		})
		if errors.Is(err, applog.ErrNotSmall) {
			return nil, appInvalid("row", "not a row of a talk among the small things")
		}
		if err != nil {
			return nil, d.appTopicError(in.Operator, err)
		}
		status := http.StatusCreated
		if repeat {
			status = http.StatusOK
		}
		return &newOut{status, appTopicChat(c)}, nil
	})
	type changeIn struct {
		AppChatPath
		Body json.RawMessage
	}
	huma.Register(a, op("update-app-chat", http.MethodPatch, chat, "Rename a topic, archive it or bring it back", "App"),
		func(ctx context.Context, in *changeIn) (*body[AppTopicChat], error) {
			if d.AppLog == nil {
				return nil, fail(errNoAppLog)
			}
			raw, err := jsonObject(in.Body)
			if err != nil {
				return nil, err
			}
			var m AppTopicChange
			if err := topicBody(schemas, changeSchema, raw, &m); err != nil {
				return nil, err
			}
			if err := checkTitle(m.Title); err != nil {
				return nil, err
			}
			c, err := d.AppLog.ChangeTopic(ctx, in.Operator, in.Chat, m.Title, m.Archived)
			if err != nil {
				return nil, d.appTopicError(in.Operator, err)
			}
			return &body[AppTopicChat]{appTopicChat(c)}, nil
		})
	remove := op("delete-app-chat", http.MethodDelete, chat, "Delete a topic with its messages, for good", "App")
	remove.DefaultStatus = http.StatusNoContent
	huma.Register(a, remove, func(ctx context.Context, in *struct{ AppChatPath }) (*struct{}, error) {
		if d.AppLog == nil {
			return nil, fail(errNoAppLog)
		}
		if err := d.AppLog.DeleteTopic(ctx, in.Operator, in.Chat); err != nil {
			return nil, d.appTopicError(in.Operator, err)
		}
		// The topic is deleted by now. What this leaves goes with the hourly job.
		var err error
		if d.AppFiles != nil {
			err = d.AppFiles.PurgeOf(ctx, in.Operator)
		} else {
			_, err = d.AppLog.PurgeOf(ctx, in.Operator)
		}
		if err != nil {
			d.Log.Warn("app: removing a deleted topic's messages; trying again later", "operator", in.Operator, "err", err)
		}
		return nil, nil
	})
	// Described only now, as for a send.
	o := a.OpenAPI().Paths[chats].Post
	o.RequestBody.Content["application/json"].Schema = newSchema
	o.Responses["200"] = &huma.Response{Description: "A repeat of the client_id: the topic as it is now", Content: o.Responses["201"].Content}
	a.OpenAPI().Paths[chat].Patch.RequestBody.Content["application/json"].Schema = changeSchema
}

// appTopicError is the answer to a change of a topic that wasn't made.
func (d *Deps) appTopicError(operator string, err error) error {
	for _, known := range []error{applog.ErrNoChat, applog.ErrTooManyTopics, applog.ErrChatBusy, applog.ErrNotTopic} {
		if errors.Is(err, known) {
			return appLogError(err)
		}
	}
	return d.appStoreError(operator, err)
}
