package api

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/auth/rbac"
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
	// request. It is under the 15 s the app is promised, the check's own time
	// and the reload of changed accounts included.
	appStreamCheck = 10 * time.Second
	// appStreamPing is how often a comment line is sent.
	appStreamPing = 15 * time.Second
	// appStreamCheckLimit is how long one check may take; a check that hangs
	// ends the stream with the reason error, still within the 15 s.
	appStreamCheckLimit = 4 * time.Second
	// appStreamReread is how often the log is read without a wake-up: one is
	// lost when the answer to a commit is.
	appStreamReread = 5 * time.Second
	// appStreamWrite is how long one write may take, counted from when the
	// connection takes no more data. On a quiet log the buffers still take what
	// is sent, so a silent client keeps its place until the connection breaks.
	appStreamWrite = 30 * time.Second
	// appStreamRetry is the Retry-After of too many streams.
	appStreamRetry = 30 * time.Second
	// appStreamBatch is how many events are read at once.
	appStreamBatch = 100
)

// The reasons of an end event beyond those of sse.Guard.
const appEndClosing = "closing"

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

// appStreams counts the open streams of each operator. The zero value is
// ready; the durations are the defaults unless a test sets them.
type appStreams struct {
	mu   sync.Mutex
	open map[string]int

	check, ping, reread time.Duration
}

// add takes a place among the operator's streams, or reports that all are
// taken. The caller gives it back with the function returned.
func (s *appStreams) add(operator string) (func(), bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.open[operator] >= appLimits.Streams {
		return nil, false
	}
	if s.open == nil {
		s.open = map[string]int{}
	}
	s.open[operator]++
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.open[operator]--; s.open[operator] == 0 {
			delete(s.open, operator)
		}
	}, true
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
		// Taken before the read, so that no change falls in between.
		changed := d.AppLog.Changed(in.Operator)
		first, err := d.AppLog.After(ctx, in.Operator, cursor, appStreamBatch)
		if err != nil {
			return nil, appCursorError(err)
		}
		done, ok := d.appStreams.add(in.Operator)
		if !ok {
			return nil, fail(&apperr.Error{Code: apperr.CodeRateLimited, Message: "too many open streams", RetryAfter: appStreamRetry})
		}
		operator := in.Operator
		return &huma.StreamResponse{Body: func(hctx huma.Context) {
			defer done()
			r, w := humago.Unwrap(hctx)
			// The route also matches HEAD, which has no body: a stream for
			// one would keep its place until the connection closes.
			if r.Method == http.MethodHead {
				w.Header().Set("Content-Type", "text/event-stream")
				return
			}
			d.appStream(r, w, operator, first, changed)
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

// appStream writes the stream until the client leaves, the server stops or a
// check fails. first is the page after the request's cursor, and changed was
// taken before it was read.
func (d *Deps) appStream(r *http.Request, w http.ResponseWriter, operator string, first applog.Page, changed <-chan struct{}) {
	ctx, cancel := context.WithCancel(r.Context())
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})
	sw, err := sse.NewWriter(&appStreamWriter{ResponseWriter: w, rc: rc})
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
		_ = sse.Guard{Check: d.appStreamAllowed(r, operator), Every: or(d.appStreams.check, appStreamCheck)}.Run(ctx, sw)
	})
	wg.Go(func() {
		if sw.Heartbeat(ctx, or(d.appStreams.ping, appStreamPing)) != nil {
			cancel()
		}
	})

	end := func(reason string) { _ = sw.Event(sse.EndEvent, "", map[string]string{"reason": reason}) }
	stopping := httpserver.Draining(r.Context())
	reread := time.NewTicker(or(d.appStreams.reread, appStreamReread))
	defer reread.Stop()
	page, ready := first, false
	for {
		for _, e := range page.Events {
			if ctx.Err() != nil {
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
				end(appEndClosing)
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
				end(appEndClosing)
				return
			case <-changed:
			case <-reread.C:
			}
		}
		changed = d.AppLog.Changed(operator)
		if page, err = d.AppLog.After(ctx, operator, at, appStreamBatch); err != nil {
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
// in the setup.
func (d *Deps) appStreamAllowed(r *http.Request, operator string) func(context.Context) error {
	return func(ctx context.Context) error {
		ctx, cancel := context.WithTimeout(ctx, appStreamCheckLimit)
		defer cancel()
		account, err := d.SignIn.Recheck(r.WithContext(ctx), rbac.Permission{Object: "app", Action: "read"})
		switch apperr.CodeOf(err) {
		case "":
		case apperr.CodeUnauthenticated:
			return sse.ErrUnauthenticated
		case apperr.CodeForbidden:
			return sse.ErrForbidden
		default:
			d.Log.Warn("app: stream check", "operator", operator, "err", err)
			return err
		}
		acc, err := d.SignIn.Accounts.AccessOf(ctx, account)
		if err == nil && !acc.Sees(operator) {
			return sse.ErrForbidden
		}
		if err == nil {
			err = d.appOperatorListed(ctx, acc, operator)
		}
		if apperr.CodeOf(err) == apperr.CodeNotFound {
			return sse.ErrForbidden
		}
		return err
	}
}

// appStreamWriter gives each write of a stream its deadline and lets nothing
// follow the end event. sse.Writer calls it under its lock.
type appStreamWriter struct {
	http.ResponseWriter
	rc    *http.ResponseController
	ended bool
}

var errAppStreamEnded = errors.New("the stream has ended")

// WriteString is what io.WriteString calls with a whole frame.
func (w *appStreamWriter) WriteString(frame string) (int, error) {
	if w.ended {
		return 0, errAppStreamEnded
	}
	w.ended = strings.HasPrefix(frame, "event: "+sse.EndEvent+"\n")
	// An error means the writer has no deadlines, as in a recorder.
	_ = w.rc.SetWriteDeadline(time.Now().Add(appStreamWrite))
	return w.Write([]byte(frame))
}

// FlushError sends what was written and lifts the deadline again: on HTTP/2
// one that passes while the stream is quiet would reset it.
func (w *appStreamWriter) FlushError() error {
	if err := w.rc.Flush(); err != nil {
		return err
	}
	_ = w.rc.SetWriteDeadline(time.Time{})
	return nil
}
