package api

import (
	"strconv"

	"github.com/aurimasniekis/go-wisp/internal/applog"
)

// The shapes of a row and of a chat's read state (docs/ios-app.md, "A row" and
// "Read state"): the snapshot, history, read state and the event stream all
// send these.

// AppRow is one row of the log. A field the row doesn't have is left out.
type AppRow struct {
	ID         int64          `json:"id"`
	Rev        int64          `json:"rev"`
	Kind       string         `json:"kind" doc:"message; later versions add others"`
	Chat       int64          `json:"chat"`
	At         string         `json:"at"`
	From       string         `json:"from" doc:"operator, assistant or system"`
	Via        string         `json:"via,omitempty" doc:"The channel it was said on, when that isn't the app"`
	ClientID   string         `json:"client_id,omitempty"`
	ReplyTo    int64          `json:"reply_to,omitempty"`
	Text       string         `json:"text,omitempty"`
	Format     string         `json:"format,omitempty" doc:"plain or markdown; there exactly when text is"`
	Group      *AppGroup      `json:"group,omitempty"`
	Transcript *AppTranscript `json:"transcript,omitempty"`
	State      string         `json:"state,omitempty" doc:"On the operator's rows: queued, taken, done or failed"`
	Progress   string         `json:"progress,omitempty"`
}

// AppGroup joins rows that belong together.
type AppGroup struct {
	Key   string `json:"key"`
	Index int    `json:"index"`
	Size  int    `json:"size"`
}

// AppTranscript is how far a voice message's transcript is.
type AppTranscript struct {
	State  string `json:"state" doc:"pending, done or failed"`
	Reason string `json:"reason,omitempty"`
}

// AppReadState is a chat's read markers.
type AppReadState struct {
	Chat      int64 `json:"chat"`
	Rev       int64 `json:"rev"`
	ReadUpTo  int64 `json:"read_up_to"`
	TakenUpTo int64 `json:"taken_up_to"`
	Unread    int   `json:"unread"`
}

func appRow(r applog.Row) AppRow {
	out := AppRow{ID: r.ID, Rev: r.Rev, Kind: r.Kind, Chat: r.Chat, At: r.At.UTC().Format(appTime), From: r.From, Via: r.Via,
		ReplyTo: r.ReplyTo, State: r.State, Progress: r.Progress}
	if r.ClientID.Valid {
		out.ClientID = strconv.FormatInt(r.ClientID.Int64, 10)
	}
	if r.Text != "" {
		out.Text, out.Format = r.Text, r.Format
	}
	if r.Group.Key != "" {
		out.Group = &AppGroup{Key: r.Group.Key, Index: r.Group.Index, Size: r.Group.Size}
	}
	if r.Transcript != "" {
		out.Transcript = &AppTranscript{State: r.Transcript, Reason: r.TranscriptReason}
	}
	return out
}

func appRows(rows []applog.Row) []AppRow {
	out := make([]AppRow, 0, len(rows))
	for _, r := range rows {
		out = append(out, appRow(r))
	}
	return out
}

func appReadState(c applog.Chat) AppReadState {
	return AppReadState{Chat: c.ID, Rev: c.Rev, ReadUpTo: c.ReadUpTo, TakenUpTo: c.TakenUpTo, Unread: c.Unread}
}
