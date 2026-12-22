package api

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/sse"
	"github.com/danielgtaylor/huma/v2"

	"github.com/aurimasniekis/go-wisp/internal/brain"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/playground"
)

var errNoPlayground = apperr.New(apperr.CodeUnavailable, "the playground is off: start wisp serve with --playground")

// OperatorPath names an operator's playground.
type OperatorPath struct {
	Operator string `path:"operator"`
}

func (d *Deps) run(operator string) (*playground.Run, error) {
	if d.Playground == nil {
		return nil, fail(errNoPlayground)
	}
	r, err := d.Playground.Get(operator)
	return r, fail(err)
}

func registerPlayground(a huma.API, d *Deps) {
	tag := "Playground"
	huma.Register(a, op("list-playgrounds", http.MethodGet, "/playground", "The running playgrounds", tag),
		func(ctx context.Context, _ *struct{}) (*body[list[playground.Info]], error) {
			out := list[playground.Info]{Items: []playground.Info{}}
			if d.Playground == nil {
				return &body[list[playground.Info]]{out}, nil
			}
			acc, err := d.access(ctx)
			if err != nil {
				return nil, err
			}
			for _, p := range d.Playground.List() {
				if acc.Sees(p.Operator) {
					out.Items = append(out.Items, p)
				}
			}
			return &body[list[playground.Info]]{out}, nil
		})
	type startIn struct {
		Operator string `path:"operator"`
		Body     struct {
			Brain bool `json:"brain" doc:"Run the brain (its sessions use the operator's real MCP servers)"`
		}
	}
	huma.Register(a, op("start-playground", http.MethodPost, "/playground/{operator}/start",
		"Start an operator's playground with the stored setup, or return the running one; asking for the brain on or off restarts it", tag),
		func(ctx context.Context, in *startIn) (*body[playground.Info], error) {
			if d.Playground == nil {
				return nil, fail(errNoPlayground)
			}
			info, err := d.Playground.Start(ctx, in.Operator, in.Body.Brain)
			return &body[playground.Info]{info}, fail(err)
		})
	huma.Register(a, op("clear-playground", http.MethodPost, "/playground/{operator}/clear",
		"Clear an operator's playground: its conversations are saved (ended), and it starts again from the stored setup with a new Front session", tag),
		func(ctx context.Context, in *OperatorPath) (*body[playground.Info], error) {
			if d.Playground == nil {
				return nil, fail(errNoPlayground)
			}
			info, err := d.Playground.Clear(ctx, in.Operator)
			return &body[playground.Info]{info}, fail(err)
		})
	huma.Register(a, op("playground-prompts", http.MethodGet, "/playground/{operator}/prompts",
		"The system prompts the operator's playground uses, and the one clearing it would use", tag),
		func(ctx context.Context, in *OperatorPath) (*body[playground.Prompts], error) {
			if d.Playground == nil {
				return nil, fail(errNoPlayground)
			}
			p, err := d.Playground.Prompts(ctx, in.Operator)
			return &body[playground.Prompts]{p}, fail(err)
		})
	huma.Register(a, op("stop-playground", http.MethodPost, "/playground/{operator}/stop", "Stop an operator's playground", tag),
		func(_ context.Context, in *OperatorPath) (*struct{}, error) {
			if d.Playground == nil {
				return nil, fail(errNoPlayground)
			}
			return nil, fail(d.Playground.Stop(in.Operator))
		})
	type sendIn struct {
		Operator string `path:"operator"`
		Body     struct {
			Source  string   `json:"source"`
			Text    string   `json:"text,omitempty" maxLength:"8000" doc:"What to say; may be empty when files are sent"`
			Files   []string `json:"files,omitempty" maxItems:"10" doc:"Files uploaded with upload-attachment (f-...), sent with the text"`
			STTConf float64  `json:"stt_conf,omitempty" minimum:"0" maximum:"1" doc:"Speech-to-text confidence, for spoken sources"`
		}
	}
	huma.Register(a, op("playground-send", http.MethodPost, "/playground/{operator}/send",
		"Say something on a source; the answer is the turn's event (it also goes to the event stream)", tag),
		func(ctx context.Context, in *sendIn) (*body[playground.Event], error) {
			r, err := d.run(in.Operator)
			if err != nil {
				return nil, err
			}
			said, files, err := d.messageFiles(in.Operator, in.Body.Text, in.Body.Files)
			if err != nil {
				return nil, fail(err)
			}
			ev, err := r.Send(ctx, in.Body.Source, strings.TrimSpace(in.Body.Text), said, in.Body.STTConf, files)
			return &body[playground.Event]{ev}, turnErr(err)
		})
	type statusIn struct {
		Operator string `path:"operator"`
		Body     struct {
			Status map[string]string `json:"status" doc:"The whole status: place, activity, audio, quiet, ..."`
		}
	}
	huma.Register(a, op("playground-status", http.MethodPost, "/playground/{operator}/status", "Replace the operator's status", tag),
		func(ctx context.Context, in *statusIn) (*body[playground.Event], error) {
			r, err := d.run(in.Operator)
			if err != nil {
				return nil, err
			}
			ev, err := r.SetStatus(ctx, front.Status(in.Body.Status))
			return &body[playground.Event]{ev}, turnErr(err)
		})
	type liveIn struct {
		Operator string `path:"operator"`
		Body     struct {
			Source string `json:"source"`
			Active bool   `json:"active"`
		}
	}
	huma.Register(a, op("playground-live", http.MethodPost, "/playground/{operator}/live", "Start or end a call on a live source", tag),
		func(ctx context.Context, in *liveIn) (*body[playground.Event], error) {
			r, err := d.run(in.Operator)
			if err != nil {
				return nil, err
			}
			ev, err := r.SetLive(ctx, in.Body.Source, in.Body.Active)
			return &body[playground.Event]{ev}, turnErr(err)
		})
	type eventIn struct {
		Operator string `path:"operator"`
		Body     struct {
			Subject string         `json:"subject" doc:"Such as evt.home.door.opened"`
			Data    map[string]any `json:"data,omitempty"`
		}
	}
	huma.Register(a, op("playground-event", http.MethodPost, "/playground/{operator}/event",
		"Send a Pulse event: for the computed status, and the brain when it runs", tag),
		func(ctx context.Context, in *eventIn) (*struct{}, error) {
			r, err := d.run(in.Operator)
			if err != nil {
				return nil, err
			}
			return nil, fail(r.Event(ctx, in.Body.Subject, in.Body.Data))
		})
	type stateIn struct {
		Operator string `path:"operator"`
		Body     struct {
			Name  string `json:"name" doc:"Such as car.driving"`
			Value any    `json:"value" doc:"Any JSON value, as Pulse states hold them"`
		}
	}
	huma.Register(a, op("playground-state", http.MethodPost, "/playground/{operator}/state",
		"Change a Pulse state: for the computed status, and the brain when it runs", tag),
		func(ctx context.Context, in *stateIn) (*struct{}, error) {
			r, err := d.run(in.Operator)
			if err != nil {
				return nil, err
			}
			return nil, fail(r.State(ctx, in.Body.Name, in.Body.Value))
		})
	type wakeIn struct {
		Operator string `path:"operator"`
		Body     struct {
			Thread string `json:"thread,omitempty" doc:"A session's thread; empty starts a new session if a routine takes it"`
			Text   string `json:"text"`
		}
	}
	huma.Register(a, op("playground-wake", http.MethodPost, "/playground/{operator}/brain/wake", "Send the brain an outside system's message", tag),
		func(_ context.Context, in *wakeIn) (*struct{}, error) {
			r, err := d.run(in.Operator)
			if err != nil {
				return nil, err
			}
			return nil, fail(r.Wake(in.Body.Thread, in.Body.Text))
		})
	huma.Register(a, op("playground-sessions", http.MethodGet, "/playground/{operator}/brain/sessions", "The brain's sessions with their holds", tag),
		func(_ context.Context, in *OperatorPath) (*body[list[brain.SessionView]], error) {
			r, err := d.run(in.Operator)
			if err != nil {
				return nil, err
			}
			return &body[list[brain.SessionView]]{list[brain.SessionView]{Items: r.Sessions()}}, nil
		})
}

// turnErr reports a failed turn: the event that says so is the body.
func turnErr(err error) error {
	if err == nil {
		return nil
	}
	if apperr.CodeOf(err) != "" && apperr.CodeOf(err) != apperr.CodeInternal {
		return fail(err)
	}
	return nil // the event carries the error; the page shows it
}

// playgroundEvents streams a playground's events as Server-Sent Events,
// after the after query parameter or Last-Event-ID. It says first which log it
// serves ("log", with where its numbers start): a page that sees another one
// drops what it shows, which was a wisp before a restart.
func (d *Deps) playgroundEvents(w http.ResponseWriter, r *http.Request) {
	if d.Playground == nil {
		writeProblem(w, r, errNoPlayground)
		return
	}
	operator := r.PathValue("operator")
	var err error
	after := int64(0)
	pos := r.URL.Query().Get("after")
	if pos == "" {
		pos = sse.LastEventID(r)
	}
	if pos != "" {
		if after, err = strconv.ParseInt(pos, 10, 64); err != nil || after < 0 {
			writeProblem(w, r, apperr.New(apperr.CodeInvalid, "after: a sequence number"))
			return
		}
	}
	_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
	sw, err := sse.NewWriter(w)
	if err != nil {
		return
	}
	hb := time.NewTicker(20 * time.Second)
	defer hb.Stop()
	// No id: the event must not move the position a reconnect resumes after. A shut down playground has no log, and
	// naming none would empty the page.
	if start := d.Playground.Since(operator); start != 0 {
		if err := sw.Event("log", "", map[string]int64{"start": start}); err != nil {
			return
		}
	}
	for {
		evs, more := d.Playground.Events(operator, after)
		for _, ev := range evs {
			if err := sw.Event("playground", strconv.FormatInt(ev.Seq, 10), ev); err != nil {
				return
			}
			after = ev.Seq
		}
		if more == nil {
			_ = sw.Event(sse.EndEvent, "", map[string]string{"reason": "shut down"})
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-more:
		case <-hb.C:
			if err := sw.Comment("heartbeat"); err != nil {
				return
			}
		}
	}
}
