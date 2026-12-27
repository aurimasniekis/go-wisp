package api

import (
	"encoding/json"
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
	Kind       string         `json:"kind" doc:"message; with inner=true also task, brain_reply, session_start, session_end, tool_call and worker; later versions add others"`
	Chat       int64          `json:"chat"`
	Topic      int64          `json:"topic,omitempty" doc:"The topic it belongs to, once its talk has ended"`
	At         string         `json:"at"`
	From       string         `json:"from" doc:"operator, assistant or system; of an inner row front or brain"`
	Via        string         `json:"via,omitempty" doc:"The channel it was said on, when that isn't the app"`
	ClientID   string         `json:"client_id,omitempty"`
	ReplyTo    int64          `json:"reply_to,omitempty"`
	Text       string         `json:"text,omitempty"`
	Format     string         `json:"format,omitempty" doc:"plain or markdown; there exactly when text is"`
	Group      *AppGroup      `json:"group,omitempty"`
	File       *AppFile       `json:"file,omitempty"`
	Transcript *AppTranscript `json:"transcript,omitempty"`
	State      string         `json:"state,omitempty" doc:"On the operator's rows: queued, taken, done or failed"`
	Progress   string         `json:"progress,omitempty"`

	// Of an inner row (docs/ios-app.md, "Inner traffic").
	Job     string               `json:"job,omitempty" doc:"The brain session it belongs to"`
	TextCut bool                 `json:"text_cut,omitempty"`
	Task    *applog.InnerTask    `json:"task,omitempty"`
	Note    *applog.InnerNote    `json:"note,omitempty"`
	Session *applog.InnerSession `json:"session,omitempty"`
	Tool    *applog.InnerTool    `json:"tool,omitempty"`
	Worker  *applog.InnerWorker  `json:"worker,omitempty"`
}

// AppFile is a row's attachment (docs/ios-app.md, "Files").
type AppFile struct {
	ID           string        `json:"id"`
	Kind         string        `json:"kind" doc:"photo, document, audio, animation, voice or video"`
	Name         string        `json:"name"`
	MIME         string        `json:"mime"`
	DetectedMIME string        `json:"detected_mime,omitempty" doc:"What the server found, when it is another type than mime"`
	Size         int64         `json:"size"`
	Width        int           `json:"width,omitempty" doc:"As displayed; with height or not at all"`
	Height       int           `json:"height,omitempty"`
	Duration     *int64        `json:"duration,omitempty" doc:"Whole seconds"`
	Waveform     string        `json:"waveform,omitempty" doc:"Of a voice message: 100 levels of 5 bits, base64"`
	Thumbnail    *AppThumbnail `json:"thumbnail,omitempty"`
	Gone         bool          `json:"gone,omitempty" doc:"The bytes are deleted"`
}

// AppThumbnail is a small picture of a file, downloaded like any file.
type AppThumbnail struct {
	ID     string `json:"id"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
	Size   int64  `json:"size"`
}

func appFile(f applog.File) AppFile {
	out := AppFile{ID: f.ID, Kind: f.Kind, Name: f.Name, MIME: f.MIME, DetectedMIME: f.DetectedMIME, Size: f.Size,
		Width: f.Width, Height: f.Height, Waveform: f.Waveform, Gone: f.Gone()}
	if f.Duration.Valid {
		out.Duration = &f.Duration.Int64
	}
	if t := f.Thumbnail; t != nil {
		out.Thumbnail = &AppThumbnail{ID: t.ID, Width: t.Width, Height: t.Height, Size: t.Size}
	}
	return out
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
	// UnreadTotal is there only on events for who asked for topics.
	UnreadTotal *int `json:"unread_total,omitempty" doc:"Of all chats, each row once; only on read events with topics=true"`
}

func appRow(r applog.Row) AppRow {
	out := AppRow{ID: r.ID, Rev: r.Rev, Kind: r.Kind, Chat: r.Chat, Topic: r.Topic, At: r.At.UTC().Format(appTime), From: r.From, Via: r.Via,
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
	if r.Attachment != nil {
		f := appFile(*r.Attachment)
		out.File = &f
	}
	if r.Transcript != "" {
		out.Transcript = &AppTranscript{State: r.Transcript, Reason: r.TranscriptReason}
	}
	if r.Inner != "" {
		var in applog.Inner
		_ = json.Unmarshal([]byte(r.Inner), &in) // the log wrote it
		out.Job, out.TextCut, out.Task, out.Note, out.Session, out.Tool = r.Job, in.TextCut, in.Task, in.Note, in.Session, in.Tool
		out.Worker = in.Worker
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
