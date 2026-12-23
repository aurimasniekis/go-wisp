package api

import (
	"context"
	"errors"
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

	"github.com/aurimasniekis/go-wisp/internal/applog"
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
	Type   string `json:"type" doc:"message, read, removed or ready; later versions add others"`
	At     string `json:"at" doc:"The server's clock when the event was stored"`
	Data   any    `json:"data" doc:"A row (message), a read state (read), {up_to} (removed) or {progress} (ready)"`
}

// AppRemoved is the data of a removed event.
type AppRemoved struct {
	UpTo int64 `json:"up_to"`
}

// AppReady is the data of a ready event: the progress still open.
type AppReady struct {
	Progress []any `json:"progress"`
}

// appStreams holds the open streams of each operator. The zero value is
// ready; the durations are the defaults unless a test sets them.
type appStreams struct {
	mu sync.Mutex
	// open has each operator's streams, oldest first.
	open map[string][]appPlace

	check, ping, reread time.Duration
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
func (s *appStreams) add(operator, by string) (replaced <-chan struct{}, done func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.open == nil {
		s.open = map[string][]appPlace{}
	}
	open := s.open[operator]
	for len(open) >= appLimits.Streams {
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
	}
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
		first, changed, err := d.appRead(ctx, in.Operator, cursor)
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
			replaced, done := d.appStreams.add(operator, by)
			defer done()
			d.appStream(r, w, operator, first, changed, replaced)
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
	return &humakit.ProblemError{Title: http.StatusText(http.StatusGone), Status: http.StatusGone, Code: code, Detail: detail}
}

// appRead reads the operator's events after cursor. changed is closed by any
// change since before the read, so that none falls between it and the wait.
func (d *Deps) appRead(ctx context.Context, operator string, cursor applog.Cursor) (page applog.Page, changed <-chan struct{}, err error) {
	changed = d.AppLog.Changed(operator)
	page, err = d.AppLog.After(ctx, operator, cursor, appStreamBatch)
	if d.appStreams.afterRead != nil {
		d.appStreams.afterRead()
	}
	return page, changed, err
}

// appStream writes the stream until the client leaves, the server stops, a
// newer stream takes its place or a check fails. first is the page after the
// request's cursor, and changed is that read's.
func (d *Deps) appStream(r *http.Request, w http.ResponseWriter, operator string, first applog.Page, changed, replaced <-chan struct{}) {
	ctx, cancel := context.WithCancel(r.Context())
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})
	out := &appStreamWriter{ResponseWriter: w, rc: rc}
	sw, err := sse.NewWriter(out)
	if err != nil {
		cancel()
		return
	}
	var wg sync.WaitGroup
	// Nothing may write once the handler has returned.
	defer wg.Wait()
	defer cancel()
	wg.Go(func() {
		defer cancel()
		// Not Every: it counts from the end of the previous check.
		beat := time.NewTicker(or(d.appStreams.check, appStreamCheck))
		defer beat.Stop()
		due := make(chan struct{})
		wg.Go(func() {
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
	wg.Go(func() {
		if sw.Heartbeat(ctx, or(d.appStreams.ping, appStreamPing)) != nil {
			cancel()
		}
	})

	stopping := httpserver.Draining(r.Context())
	// A write that a stalled client blocks sees neither channel: it gets a
	// deadline.
	wg.Go(func() {
		select {
		case <-ctx.Done():
			return
		case <-stopping:
		case <-replaced:
		}
		out.hurry(appStreamLastWrite)
	})
	end := func(reason string) { _ = sw.Event(sse.EndEvent, "", map[string]string{"reason": reason}) }
	// last ends a stream that has to go now; what it writes is hurried.
	last := func(reason string) {
		out.hurry(appStreamLastWrite)
		end(reason)
	}
	reread := time.NewTicker(or(d.appStreams.reread, appStreamReread))
	defer reread.Stop()
	page, ready := first, false
	for {
		for _, e := range page.Events {
			if ctx.Err() != nil {
				return
			}
			if closed(replaced) {
				last(appEndReplaced)
				return
			}
			// The write limit of a stop already runs: end while there is
			// time for it.
			if closed(stopping) {
				last(appEndClosing)
				return
			}
			if err := sendAppEvent(sw, e); err != nil {
				return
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
			// ready follows a read after which nothing changed, so every
			// event stored before it has been sent.
			if !ready && !closed(changed) {
				ready = true
				if err := sw.Event("ready", "", AppEvent{Cursor: string(at), Type: "ready",
					At: time.Now().UTC().Format(appTime), Data: AppReady{Progress: []any{}}}); err != nil {
					return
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
			case <-reread.C:
			}
		}
		if page, changed, err = d.appRead(ctx, operator, at); err != nil {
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

func sendAppEvent(sw *sse.Writer, e applog.Event) error {
	out := AppEvent{Cursor: string(e.Cursor), Type: e.Type, At: e.At.UTC().Format(appTime)}
	switch {
	case e.Message != nil:
		out.Data = appRow(*e.Message)
	case e.Read != nil:
		out.Data = appReadState(*e.Read)
	default:
		out.Data = AppRemoved{UpTo: e.UpTo}
	}
	return sw.Event(e.Type, string(e.Cursor), out)
}

// appStreamAllowed repeats the checks of a new request for an open stream:
// the credential, the permission and the operator, in the account's links and
// in the setup. The checks read one after another, so an account deleted
// between two of them can look forbidden: a refusal checks the credential once
// more, and says unauthenticated when it is gone.
func (d *Deps) appStreamAllowed(r *http.Request, operator string) func(context.Context) error {
	return func(ctx context.Context) error {
		if d.appStreams.checking != nil {
			d.appStreams.checking()
		}
		ctx, cancel := context.WithTimeout(ctx, appStreamCheckLimit)
		defer cancel()
		perm := rbac.Permission{Object: "app", Action: "read"}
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
			d.Log.Warn("app: stream check", "operator", operator, "err", err)
			return err
		}
		if d.appStreams.rechecked != nil {
			d.appStreams.rechecked()
		}
		acc, err := d.SignIn.Accounts.AccessOf(ctx, account)
		if err == nil && !acc.Sees(operator) {
			return forbidden()
		}
		if err == nil {
			err = d.appOperatorListed(ctx, acc, operator)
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
