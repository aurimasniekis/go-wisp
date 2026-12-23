package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/danielgtaylor/huma/v2"

	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/iosapp"
)

// The app's routes that read the log: snapshot, history and read state. The
// operator in their path was checked before they run (scoped).

// AppSnapshot is what the app starts from: one consistent read, so that the
// events after Cursor are exactly what changed since.
type AppSnapshot struct {
	Cursor      string    `json:"cursor" doc:"Where to open the event stream"`
	RemovedUpTo int64     `json:"removed_up_to" doc:"The server no longer has rows with this id or a lower one"`
	Chats       []AppChat `json:"chats"`
}

// AppChat is a chat with its read state and newest rows.
type AppChat struct {
	ID        int64    `json:"id"`
	Kind      string   `json:"kind" doc:"quick; later versions add others"`
	Rev       int64    `json:"rev" doc:"Of read_up_to, taken_up_to and unread"`
	ReadUpTo  int64    `json:"read_up_to"`
	TakenUpTo int64    `json:"taken_up_to"`
	Unread    int      `json:"unread"`
	Messages  []AppRow `json:"messages" doc:"The newest rows, oldest first"`
	HasMore   bool     `json:"has_more" doc:"Whether history has older rows"`
}

// AppHistory is a page of a chat's older rows.
type AppHistory struct {
	Messages []AppRow `json:"messages" doc:"Oldest first"`
	HasMore  bool     `json:"has_more" doc:"Whether there are older rows"`
}

// AppRead moves a chat's read marker.
type AppRead struct {
	UpTo int64 `json:"up_to" minimum:"0" maximum:"2147483647" doc:"The id of the newest row that was read"`
}

var errNoAppLog = apperr.New(apperr.CodeUnavailable, "the app's log is not set up")

// appLogError maps the log's errors to the app's.
func appLogError(err error) error {
	if errors.Is(err, applog.ErrNoChat) {
		err = apperr.New(apperr.CodeNotFound, "chat not found")
	}
	return fail(err)
}

// AppOperatorPath and AppChatPath are exported: Huma fills no field of an
// embedded type that isn't.
type AppOperatorPath struct {
	Operator string `path:"operator"`
}

type AppChatPath struct {
	AppOperatorPath
	Chat int64 `path:"chat"`
}

// AppInner asks for inner rows. It isn't a bool, as Huma reads 1 and T as true.
type AppInner struct {
	Inner string `query:"inner" enum:"true,false" doc:"true: the inner rows too (docs/ios-app.md, Inner traffic)"`
}

func (i AppInner) wanted() bool { return i.Inner == "true" }

// AppToolCall are the details of a tool call.
type AppToolCall struct {
	ID        int64           `json:"id"`
	Input     json.RawMessage `json:"input,omitempty" doc:"The arguments, a JSON object of at most 64 KiB"`
	InputCut  bool            `json:"input_cut,omitempty"`
	Output    string          `json:"output,omitempty" doc:"What the tool gave, at most 64 KiB"`
	OutputCut bool            `json:"output_cut,omitempty"`
}

func registerAppLog(a huma.API, d *Deps) {
	type snapshotIn struct {
		AppOperatorPath
		Messages int `query:"messages" minimum:"1" maximum:"200" default:"50" doc:"How many of each chat's newest rows"`
	}
	huma.Register(a, op("get-app-snapshot", http.MethodGet, "/app/{operator}/snapshot",
		"The iOS app's chats with their newest rows, and the cursor to follow from", "App"),
		func(ctx context.Context, in *snapshotIn) (*body[AppSnapshot], error) {
			if d.AppLog == nil {
				return nil, fail(errNoAppLog)
			}
			s, err := d.AppLog.Snapshot(ctx, in.Operator, in.Messages)
			if err != nil {
				return nil, appLogError(err)
			}
			out := AppSnapshot{Cursor: string(s.Cursor), RemovedUpTo: s.RemovedUpTo, Chats: []AppChat{}}
			for _, c := range s.Chats {
				out.Chats = append(out.Chats, AppChat{ID: c.ID, Kind: c.Kind, Rev: c.Rev, ReadUpTo: c.ReadUpTo,
					TakenUpTo: c.TakenUpTo, Unread: c.Unread, Messages: appRows(c.Rows), HasMore: c.HasMore})
			}
			return &body[AppSnapshot]{out}, nil
		})
	type historyIn struct {
		AppChatPath
		Before int64 `query:"before" minimum:"1" doc:"Only rows with a lower id; without it, the newest"`
		Limit  int   `query:"limit" minimum:"1" maximum:"200" default:"50"`
		AppInner
	}
	huma.Register(a, op("list-app-messages", http.MethodGet, "/app/{operator}/chats/{chat}/messages",
		"A page of a chat's rows for the iOS app, backwards from before", "App"),
		func(ctx context.Context, in *historyIn) (*body[AppHistory], error) {
			if d.AppLog == nil {
				return nil, fail(errNoAppLog)
			}
			read := d.AppLog.History
			if in.wanted() {
				read = d.AppLog.AllHistory
				if err := d.AppLog.BeginInner(ctx, in.Operator); err != nil {
					return nil, fail(err)
				}
			}
			rows, more, err := read(ctx, in.Operator, in.Chat, in.Before, in.Limit)
			if err != nil {
				return nil, appLogError(err)
			}
			return &body[AppHistory]{AppHistory{Messages: appRows(rows), HasMore: more}}, nil
		})
	type toolIn struct {
		AppOperatorPath
		ID int64 `path:"id" doc:"The id of the call's row"`
	}
	huma.Register(a, op("get-app-tool-call", http.MethodGet, "/app/{operator}/tools/{id}",
		"A tool call's input and output for the iOS app", "App"),
		func(ctx context.Context, in *toolIn) (*body[AppToolCall], error) {
			if d.IOSApp == nil {
				return nil, fail(errNoAppLog)
			}
			c, err := d.IOSApp.ToolCall(ctx, in.Operator, in.ID)
			switch {
			case errors.Is(err, iosapp.ErrCallUnknown):
				return nil, appProblem(http.StatusNotFound, "call_unknown", "unknown tool call")
			case errors.Is(err, iosapp.ErrOutputGone):
				return nil, appProblem(http.StatusGone, "output_gone", "the details of this call are gone")
			case err != nil:
				return nil, fail(err)
			}
			return &body[AppToolCall]{AppToolCall{in.ID, c.Input, c.InputCut, c.Output, c.OutputCut}}, nil
		})
	type readIn struct {
		AppChatPath
		Body AppRead
	}
	huma.Register(a, op("read-app-chat", http.MethodPost, "/app/{operator}/chats/{chat}/read",
		"Move a chat's read marker forward", "App"),
		func(ctx context.Context, in *readIn) (*body[AppReadState], error) {
			if d.AppLog == nil {
				return nil, fail(errNoAppLog)
			}
			c, err := d.AppLog.MarkRead(ctx, in.Operator, in.Chat, in.Body.UpTo)
			if err != nil {
				return nil, appLogError(err)
			}
			return &body[AppReadState]{appReadState(c)}, nil
		})
}
