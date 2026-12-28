package api

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/auth/rbac"
	"github.com/aurimasniekis/go-x/auth/webapi"
	"github.com/aurimasniekis/go-x/httpserver"
	"github.com/aurimasniekis/go-x/humakit"
	"github.com/aurimasniekis/go-x/sse"
	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/aurimasniekis/go-wisp/internal/accounts"
	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/iosapp"
)

// The iOS app's event stream (docs/ios-app.md, "Events"). It reads the log's
// events after a cursor and follows them; the operator in the path was checked
// before it runs (scoped), and is checked again while it is open.

const (
	// appStreamCheck is how often an open stream repeats the checks of a new
	// request. The checks start on a fixed beat, however long each one takes,
	// so the end comes within the 15 s the app is promised, a slow check and
	// the reload of changed accounts included.
	appStreamCheck = 5 * time.Second
	// appStreamPing is how often a comment line is sent.
	appStreamPing = 15 * time.Second
	// appStreamCheckLimit is how long one check may take; a check that hangs
	// ends the stream with the reason error, still within the 15 s. It is
	// under appStreamCheck.
	appStreamCheckLimit = 4 * time.Second
	// appStreamReread is how often the log is read without a wake-up: one is
	// lost when the answer to a commit is.
	appStreamReread = 5 * time.Second
	// appStreamWrite is how long one write may take, counted from when the
	// connection takes no more data. On a quiet log the buffers still take what
	// is sent, so a silent client keeps its place until the connection breaks or
	// newer streams take it.
	appStreamWrite = 30 * time.Second
	// appStreamLastWrite is what is left for writing once the server stops or
	// the stream is replaced: a stalled client holds neither up.
	appStreamLastWrite = time.Second
	// appStreamRepeat is how often an open progress is sent again.
	appStreamRepeat = 8 * time.Second
	// appStreamBatch is how many events are read at once.
	appStreamBatch = 100
)

// The reasons of an end event beyond those of sse.Guard.
const (
	appEndClosing  = "closing"
	appEndReplaced = "replaced"
)

// AppEvent is the envelope of every event of the stream but end.
type AppEvent struct {
	Cursor string `json:"cursor" doc:"Where to resume after this event"`
	Type   string `json:"type" doc:"message, read, removed, ready or progress, with topics=true also chat and gone; later versions add others"`
	At     string `json:"at" doc:"The server's clock when the event was stored"`
	Data   any    `json:"data" doc:"A row (message), a read state (read), {up_to} (removed), a topic (chat), {id} (gone), {progress} (ready) or a progress (progress)"`
}

// AppRemoved is the data of a removed event.
type AppRemoved struct {
	UpTo int64 `json:"up_to"`
}

// AppTopicEvent is the data of a chat event: the topic as it is now, or that it
// was deleted.
type AppTopicEvent struct {
	Chat    int64     `json:"chat"`
	Topic   *AppTopic `json:"topic,omitempty"`
	Deleted bool      `json:"deleted,omitempty"`
	// UnreadTotal changes without a read event when a topic goes.
	UnreadTotal int `json:"unread_total" doc:"Of all chats, each row once"`
}

// AppGone is the data of a gone event.
type AppGone struct {
	ID int64 `json:"id"`
}

// AppReady is the data of a ready event: the progress still open.
type AppReady struct {
	Progress []AppProgress `json:"progress"`
}

// AppProgress is the data of a progress event: the whole state of one.
type AppProgress struct {
	Chat    int64  `json:"chat"`
	Topic   int64  `json:"topic,omitempty" doc:"The topic it is of, when that is known"`
	ID      string `json:"id"`
	Message int64  `json:"message,omitempty" doc:"The operator's row that caused it"`
	Holds   bool   `json:"holds" doc:"Whether the app may keep back the operator's next message"`
	State   string `json:"state" doc:"waiting, transcribing, thinking, handed_over, working, note_received or ended; later versions add others"`
	Since   string `json:"since" doc:"When this progress began"`
	Outcome string `json:"outcome,omitempty" doc:"With ended: no_message, failed, replaced or delayed"`
}

func appProgress(p iosapp.Progress) AppProgress {
	return AppProgress{Chat: p.Chat, Topic: p.Topic, ID: p.ID, Message: p.Message, Holds: p.Holds, State: p.State,
		Since: p.Since.UTC().Format(appTime), Outcome: p.Outcome}
}

// appProgressSent is what one stream has said of progress.
type appProgressSent struct {
	// open are the open ones as they were last sent, by chat.
	open map[int64]sentProgress
	// over are the ids that have ended for this stream: none is sent again.
	over map[string]bool
}

type sentProgress struct {
	AppProgress
	at time.Time
}

// row notes the progress that a row just sent has ended.
func (s *appProgressSent) row(id string) {
	if id == "" {
		return
	}
	s.over[id] = true
	maps.DeleteFunc(s.open, func(_ int64, p sentProgress) bool { return p.ID == id })
}

// now are the open ones the app is to have, by chat.
func (s *appProgressSent) now(v iosapp.ProgressView, topics bool) map[int64]AppProgress {
	out := map[int64]AppProgress{}
	for _, p := range v.Open {
		if !s.over[p.ID] && (topics || p.Chat == applog.QuickChat) {
			out[p.Chat] = appProgress(p)
		}
	}
	return out
}

// send notes that p is sent now.
func (s *appProgressSent) send(p AppProgress) AppProgress {
	s.open[p.Chat] = sentProgress{p, time.Now()}
	return p
}

// due is when the next open one is to be sent again; zero for none. While its
// row is being stored there is nothing to repeat.
func (s *appProgressSent) due(v iosapp.ProgressView, repeat time.Duration) (at time.Time) {
	for chat, p := range s.open {
		if next := p.at.Add(repeat); !slices.Contains(v.Ending, chat) && (at.IsZero() || next.Before(at)) {
			at = next
		}
	}
	return at
}

// next are the progress events to send now, chat by chat: the end of the one the
// app has, when it ended without a row, and the open one, when it changed or is
// due again.
func (s *appProgressSent) next(v iosapp.ProgressView, repeat time.Duration, topics bool) []AppProgress {
	var out []AppProgress
	open := s.now(v, topics)
	chats := map[int64]bool{}
	for chat := range s.open {
		chats[chat] = true
	}
	for chat := range open {
		chats[chat] = true
	}
	for _, chat := range slices.Sorted(maps.Keys(chats)) {
		if slices.Contains(v.Ending, chat) {
			continue // its row is coming
		}
		last, had := s.open[chat]
		now, is := open[chat]
		if had && last.ID != now.ID {
			i := slices.IndexFunc(v.Ended, func(p iosapp.Progress) bool { return p.ID == last.ID })
			switch {
			case i < 0: // too long ago to know how
				e := last.AppProgress
				e.State, e.Holds, e.Outcome = iosapp.ProgressEnded, false, iosapp.OutcomeReplaced
				out = append(out, e)
			case v.Ended[i].Outcome != "":
				out = append(out, appProgress(v.Ended[i]))
			}
			s.over[last.ID] = true
			delete(s.open, chat)
			had = false
		}
		if is && (!had || now != last.AppProgress || time.Since(last.at) >= repeat) {
			out = append(out, s.send(now))
		}
	}
	return out
}

// appStreams holds the open streams of each operator. The zero value is
// ready; the durations are the defaults unless a test sets them.
type appStreams struct {
	mu sync.Mutex
	// open has each operator's streams, oldest first.
	open map[string][]appPlace

	check, ping, reread, repeat time.Duration
	// checking runs at the start of each check, and afterRead after each read
	// of the log, before the stream looks at what changed (tests).
	checking, afterRead func()
	// rechecked runs in a check after the credential held, before the account
	// is read (tests).
	rechecked func()
	// refused runs in a check that refuses, before its second look at the
	// credential (tests).
	refused func()
}

// appPlace is one open stream's place.
type appPlace struct {
	// by is the credential it was opened with.
	by string
	// replaced is closed when a newer stream takes the place.
	replaced chan struct{}
}

// add takes a place among the operator's streams for one opened with the
// credential by. When all are taken, the oldest stream of the same credential,
// and only without one the operator's oldest, loses its place at once and its
// channel is closed. replaced is the new stream's channel; done gives the place
// back.
func (s *appStreams) add(operator, by string, most int) (replaced <-chan struct{}, done func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.open == nil {
		s.open = map[string][]appPlace{}
	}
	open := s.open[operator]
	for len(open) >= most {
		i := max(0, slices.IndexFunc(open, func(p appPlace) bool { return p.by == by }))
		close(open[i].replaced)
		open = slices.Delete(open, i, i+1)
	}
	mine := make(chan struct{})
	s.open[operator] = append(open, appPlace{by: by, replaced: mine})
	return mine, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.open[operator] = slices.DeleteFunc(s.open[operator], func(p appPlace) bool { return p.replaced == mine })
		if len(s.open[operator]) == 0 {
			delete(s.open, operator)
		}
	}
}

func registerAppStream(a huma.API, d *Deps) {
	type eventsIn struct {
		AppOperatorPath
		// No maxLength: Huma would answer a long one with 422, and it is a
		// cursor_unknown.
		Cursor      string `query:"cursor" doc:"Where to resume: the cursor of a snapshot or of an event"`
		LastEventID string `header:"Last-Event-ID" doc:"The same, when the query has none"`
		AppInner
		AppTopics
	}
	a.OpenAPI().Components.Schemas.Schema(reflect.TypeFor[AppReady](), true, "AppReady")
	a.OpenAPI().Components.Schemas.Schema(reflect.TypeFor[AppTopicEvent](), true, "AppTopicEvent")
	a.OpenAPI().Components.Schemas.Schema(reflect.TypeFor[AppGone](), true, "AppGone")
	o := op("stream-app-events", http.MethodGet, "/app/{operator}/events",
		"The iOS app's event stream: the events after a cursor, then new ones", "App")
	o.Responses = map[string]*huma.Response{"200": {Description: "Server-sent events; the data of each but end is an AppEvent",
		Content: map[string]*huma.MediaType{"text/event-stream": {
			Schema: a.OpenAPI().Components.Schemas.Schema(reflect.TypeFor[AppEvent](), true, "AppEvent")}}}}
	huma.Register(a, o, func(ctx context.Context, in *eventsIn) (*huma.StreamResponse, error) {
		if d.AppLog == nil {
			return nil, fail(errNoAppLog)
		}
		cursor := applog.Cursor(in.Cursor)
		if cursor == "" {
			cursor = applog.Cursor(in.LastEventID)
		}
		if cursor == "" {
			return nil, fail(&apperr.Error{Code: apperr.CodeInvalid, Message: "validation failed",
				Fields: []apperr.FieldError{{Field: "query.cursor", Message: "send the cursor of a snapshot or of an event"}}})
		}
		if !cursor.WellFormed() {
			return nil, appCursorError(applog.ErrCursorUnknown)
		}
		if in.wanted() {
			if err := d.AppLog.BeginInner(ctx, in.Operator); err != nil {
				return nil, fail(err)
			}
		}
		if in.topics() {
			if err := d.AppLog.BeginTalks(ctx, in.Operator); err != nil {
				return nil, fail(err)
			}
		}
		want := applog.Want{Inner: in.wanted(), Topics: in.topics()}
		progress, progressed := d.appProgressOf(in.Operator) // before the read, as in the stream
		first, changed, err := d.appRead(ctx, in.Operator, cursor, want)
		if err != nil {
			return nil, appCursorError(err)
		}
		operator := in.Operator
		// A token or a session: one of the two ids is empty.
		p, _ := webapi.PrincipalFrom(ctx)
		by := p.TokenID + p.SessionID
		return &huma.StreamResponse{Body: func(hctx huma.Context) {
			r, w := humago.Unwrap(hctx)
			// The route also matches HEAD, which has no body: a stream for
			// one would keep a place until the connection closes.
			if r.Method == http.MethodHead {
				w.Header().Set("Content-Type", "text/event-stream")
				return
			}
			replaced, done := d.appStreams.add(operator, by, appLimits.Streams)
			defer done()
			d.appStream(r, w, operator, want, appRead{first, changed, progress, progressed}, replaced)
		}}, nil
	})
}

// appCursorError maps a cursor that can't be resumed to its 410.
func appCursorError(err error) error {
	code, detail := "", ""
	switch {
	case errors.Is(err, applog.ErrCursorExpired):
		code, detail = "cursor_expired", "the events after this cursor are gone: take a new snapshot"
	case errors.Is(err, applog.ErrCursorUnknown):
		code, detail = "cursor_unknown", "unknown cursor: take a new snapshot"
	default:
		return fail(err)
	}
	return appProblem(http.StatusGone, code, detail)
}

func appProblem(status int, code, detail string) error {
	return &humakit.ProblemError{Title: http.StatusText(status), Status: status, Code: code, Detail: detail}
}

// appRead is one read of the log, with the progress as it was just before:
// whatever that says, the rows it is about are in this read or an earlier one.
type appRead struct {
	page    applog.Page
	changed <-chan struct{}

	progress   iosapp.ProgressView
	progressed <-chan struct{}
}

// appProgressOf is the operator's progress; none without the app's gateway.
func (d *Deps) appProgressOf(operator string) (iosapp.ProgressView, <-chan struct{}) {
	if d.IOSApp == nil {
		return iosapp.ProgressView{}, nil
	}
	return d.IOSApp.Progress(operator)
}

// appRead reads the operator's events after cursor. changed is closed by any
// change since before the read, so that none falls between it and the wait.
func (d *Deps) appRead(ctx context.Context, operator string, cursor applog.Cursor, want applog.Want) (page applog.Page, changed <-chan struct{}, err error) {
	changed = d.AppLog.Changed(operator)
	page, err = d.AppLog.AfterFor(ctx, operator, cursor, appStreamBatch, want)
	if d.appStreams.afterRead != nil {
		d.appStreams.afterRead()
	}
	return page, changed, err
}

// appConn is an open stream of the app: the guard and the heartbeat that run
// beside it, and how it ends.
type appConn struct {
	ctx      context.Context
	cancel   context.CancelFunc
	sw       *sse.Writer
	out      *appStreamWriter
	wg       sync.WaitGroup
	stopping <-chan struct{}
	replaced <-chan struct{}
}

// openAppConn starts an event stream for the operator. Its caller closes it.
func (d *Deps) openAppConn(r *http.Request, w http.ResponseWriter, operator string, replaced <-chan struct{}) (*appConn, error) {
	ctx, cancel := context.WithCancel(r.Context())
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})
	out := &appStreamWriter{ResponseWriter: w, rc: rc}
	sw, err := sse.NewWriter(out)
	if err != nil {
		cancel()
		return nil, err
	}
	c := &appConn{ctx: ctx, cancel: cancel, sw: sw, out: out, stopping: httpserver.Draining(r.Context()), replaced: replaced}
	c.wg.Go(func() {
		defer cancel()
		// Not Every: it counts from the end of the previous check.
		beat := time.NewTicker(or(d.appStreams.check, appStreamCheck))
		defer beat.Stop()
		due := make(chan struct{})
		c.wg.Go(func() {
			for {
				select {
				case <-ctx.Done():
					return
				case <-beat.C:
				}
				select {
				case <-ctx.Done():
					return
				case due <- struct{}{}:
				}
			}
		})
		_ = sse.Guard{Check: d.appStreamAllowed(r, operator), Signal: due}.Run(ctx, sw)
	})
	c.wg.Go(func() {
		if sw.Heartbeat(ctx, or(d.appStreams.ping, appStreamPing)) != nil {
			cancel()
		}
	})
	// A write that a stalled client blocks sees neither channel: it gets a
	// deadline.
	c.wg.Go(func() {
		select {
		case <-ctx.Done():
			return
		case <-c.stopping:
		case <-replaced:
		}
		out.hurry(appStreamLastWrite)
	})
	return c, nil
}

// close stops what runs beside the stream. Nothing may write once the handler
// has returned.
func (c *appConn) close() {
	c.cancel()
	c.wg.Wait()
}

func (c *appConn) end(reason string) {
	_ = c.sw.Event(sse.EndEvent, "", map[string]string{"reason": reason})
}

// last ends a stream that has to go now; what it writes is hurried.
func (c *appConn) last(reason string) {
	c.out.hurry(appStreamLastWrite)
	c.end(reason)
}

// going ends a stream that was replaced or whose server stops, and says
// whether it did.
func (c *appConn) going() bool {
	switch {
	case closed(c.replaced):
		c.last(appEndReplaced)
	case closed(c.stopping):
		c.last(appEndClosing)
	default:
		return false
	}
	return true
}

// appStream writes the stream, with what want asks for, until the client
// leaves, the server stops, a newer stream takes its place or a check fails. first is the page after the
// request's cursor, with what was there before it.
func (d *Deps) appStream(r *http.Request, w http.ResponseWriter, operator string, want applog.Want, first appRead, replaced <-chan struct{}) {
	c, err := d.openAppConn(r, w, operator, replaced)
	if err != nil {
		return
	}
	defer c.close()
	ctx, sw, stopping := c.ctx, c.sw, c.stopping
	end, last := c.end, c.last
	reread := time.NewTicker(or(d.appStreams.reread, appStreamReread))
	defer reread.Stop()
	read, ready := first, false
	sent := &appProgressSent{open: map[int64]sentProgress{}, over: map[string]bool{}}
	repeat := or(d.appStreams.repeat, appStreamRepeat)
	// send sends an event that isn't history.
	send := func(typ string, at applog.Cursor, data any) error {
		return sw.Event(typ, "", AppEvent{Cursor: string(at), Type: typ, At: time.Now().UTC().Format(appTime), Data: data})
	}
	for {
		page, changed := read.page, read.changed
		for _, e := range page.Events {
			if ctx.Err() != nil {
				return
			}
			// The write limit of a stop already runs: end while there is
			// time for it.
			if c.going() {
				return
			}
			if err := sendAppEvent(sw, e, want.Topics); err != nil {
				return
			}
			if e.Message != nil {
				sent.row(e.Message.Progress)
			}
		}
		at := page.Next
		if page.More {
			select {
			case <-stopping:
				last(appEndClosing)
				return
			case <-replaced:
				last(appEndReplaced)
				return
			default:
			}
		} else {
			// ready and progress follow a read after which nothing changed, so
			// every event stored before them has been sent.
			var due <-chan time.Time
			if !closed(changed) {
				if !ready {
					ready = true
					open := []AppProgress{}
					now := sent.now(read.progress, want.Topics)
					for _, chat := range slices.Sorted(maps.Keys(now)) {
						open = append(open, sent.send(now[chat]))
					}
					if err := send("ready", at, AppReady{Progress: open}); err != nil {
						return
					}
				} else {
					for _, p := range sent.next(read.progress, repeat, want.Topics) {
						if err := send("progress", at, p); err != nil {
							return
						}
					}
				}
				if at := sent.due(read.progress, repeat); !at.IsZero() {
					due = time.After(time.Until(at))
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-stopping:
				last(appEndClosing)
				return
			case <-replaced:
				last(appEndReplaced)
				return
			case <-changed:
			case <-read.progressed:
			case <-due:
			case <-reread.C:
			}
		}
		read.progress, read.progressed = d.appProgressOf(operator)
		if read.page, read.changed, err = d.appRead(ctx, operator, at, want); err != nil {
			// The events after the position can have been pruned under a slow
			// reader. The app reconnects with its cursor, which is no later,
			// and then gets the 410 cursor_expired.
			if ctx.Err() == nil {
				if !errors.Is(err, applog.ErrCursorExpired) {
					d.Log.Warn("app: stream", "operator", operator, "err", err)
				}
				end(sse.ReasonError)
			}
			return
		}
	}
}

func closed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// or returns d, or def when d is 0.
func or(d, def time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return def
}

func sendAppEvent(sw *sse.Writer, e applog.Event, topics bool) error {
	out := AppEvent{Cursor: string(e.Cursor), Type: e.Type, At: e.At.UTC().Format(appTime)}
	switch {
	case e.Message != nil:
		out.Data = appRow(*e.Message)
	case e.Read != nil:
		s := appReadState(*e.Read)
		if topics {
			s.UnreadTotal = &e.UnreadTotal
		}
		out.Data = s
	case e.Topic != nil:
		out.Data = AppTopicEvent{Chat: e.Topic.ID, Topic: appTopic(*e.Topic), Deleted: e.Topic.Topic.Deleted, UnreadTotal: e.UnreadTotal}
	case e.Gone != 0:
		out.Data = AppGone{ID: e.Gone}
	default:
		out.Data = AppRemoved{UpTo: e.UpTo}
	}
	return sw.Event(e.Type, string(e.Cursor), out)
}

// appStreamAllowed is streamAllowed for a stream of the app: the operator must
// also be in the setup.
func (d *Deps) appStreamAllowed(r *http.Request, operator string) func(context.Context) error {
	return d.streamAllowed(r, rbac.Permission{Object: "app", Action: "read"}, func(ctx context.Context, acc accounts.Access) error {
		if !acc.Sees(operator) {
			return errNotYours("operator", operator)
		}
		return d.appOperatorListed(ctx, acc, operator)
	})
}

// streamAllowed repeats the checks of a new request for an open stream: the
// credential, the permission, and with sees what the account may see. The
// checks read one after another, so an account deleted between two of them can
// look forbidden: a refusal checks the credential once more, and says
// unauthenticated when it is gone.
func (d *Deps) streamAllowed(r *http.Request, perm rbac.Permission, sees func(context.Context, accounts.Access) error) func(context.Context) error {
	return func(ctx context.Context) error {
		if d.appStreams.checking != nil {
			d.appStreams.checking()
		}
		ctx, cancel := context.WithTimeout(ctx, appStreamCheckLimit)
		defer cancel()
		forbidden := func() error {
			if d.appStreams.refused != nil {
				d.appStreams.refused()
			}
			if _, err := d.SignIn.Recheck(r.WithContext(ctx), perm); apperr.CodeOf(err) == apperr.CodeUnauthenticated {
				return sse.ErrUnauthenticated
			}
			return sse.ErrForbidden
		}
		account, err := d.SignIn.Recheck(r.WithContext(ctx), perm)
		switch apperr.CodeOf(err) {
		case "":
		case apperr.CodeUnauthenticated:
			return sse.ErrUnauthenticated
		case apperr.CodeForbidden:
			return forbidden()
		default:
			d.Log.Warn("api: stream check", "path", r.URL.Path, "err", err)
			return err
		}
		if d.appStreams.rechecked != nil {
			d.appStreams.rechecked()
		}
		acc, err := d.SignIn.Accounts.AccessOf(ctx, account)
		if err == nil {
			err = sees(ctx, acc)
		}
		if apperr.CodeOf(err) == apperr.CodeNotFound {
			return forbidden()
		}
		return err
	}
}

// appStreamWriter gives each write of a stream its deadline and lets nothing
// follow the end event. sse.Writer calls it under its lock; hurry is called
// without it, while a write may be blocked.
type appStreamWriter struct {
	http.ResponseWriter
	rc    *http.ResponseController
	ended bool

	mu sync.Mutex
	// by is the deadline of everything still to be written, once set.
	by time.Time
}

var errAppStreamEnded = errors.New("the stream has ended")

// hurry gives all that is still to be written, a blocked write included, this
// long. Only the first call counts.
func (w *appStreamWriter) hurry(within time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.by.IsZero() {
		w.by = time.Now().Add(within)
		_ = w.rc.SetWriteDeadline(w.by)
	}
}

// deadline sets the connection's write deadline to t, unless hurried.
func (w *appStreamWriter) deadline(t time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.by.IsZero() {
		// An error means the writer has no deadlines, as in a recorder.
		_ = w.rc.SetWriteDeadline(t)
	}
}

// WriteString is what io.WriteString calls with a whole frame.
func (w *appStreamWriter) WriteString(frame string) (int, error) {
	if w.ended {
		return 0, errAppStreamEnded
	}
	w.ended = strings.HasPrefix(frame, "event: "+sse.EndEvent+"\n")
	w.deadline(time.Now().Add(appStreamWrite))
	return w.Write([]byte(frame))
}

// FlushError sends what was written and lifts the deadline again: on HTTP/2
// one that passes while the stream is quiet would reset it.
func (w *appStreamWriter) FlushError() error {
	if err := w.rc.Flush(); err != nil {
		return err
	}
	w.deadline(time.Time{})
	return nil
}
