package api

import (
	"context"
	"net/http"
	"time"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/danielgtaylor/huma/v2"

	"github.com/aurimasniekis/go-wisp/internal/brain"
	"github.com/aurimasniekis/go-wisp/internal/conversation"
	"github.com/aurimasniekis/go-wisp/internal/live"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

func registerBrain(a huma.API, d *Deps) {
	tag := "Brain"
	huma.Register(a, op("live-brains", http.MethodGet, "/brain/live",
		"The live assistants' brains with their sessions and holds (the playground's are under /playground)", tag),
		func(ctx context.Context, _ *struct{}) (*body[list[live.Brain]], error) {
			out := list[live.Brain]{Items: []live.Brain{}}
			if d.Live == nil {
				return &body[list[live.Brain]]{out}, nil
			}
			acc, err := d.access(ctx)
			if err != nil {
				return nil, err
			}
			for _, b := range d.Live.Brains() {
				if acc.Sees(b.Operator) {
					out.Items = append(out.Items, b)
				}
			}
			return &body[list[live.Brain]]{out}, nil
		})
	type sessionsIn struct {
		Operator   string `query:"operator"`
		Origin     string `query:"origin" doc:"Only sessions started by this origin (front, routine, event, state, schedule, api)"`
		Problems   bool   `query:"problems" doc:"Only sessions with problems or a failed outcome"`
		State      string `query:"state" enum:"open,ended," doc:"Open sessions (no end yet) or ended ones"`
		Playground string `query:"playground" enum:"true,false," doc:"Only playground sessions (true) or real ones (false)"`
		Before     string `query:"before" doc:"next_before of the previous page"`
		Limit      int    `query:"limit" minimum:"1" maximum:"200" default:"50"`
	}
	huma.Register(a, op("brain-sessions", http.MethodGet, "/brain/sessions",
		"Brain sessions from their items, newest first: purpose, turns, cost, end and conversation", tag),
		func(ctx context.Context, in *sessionsIn) (*body[list[conversation.BrainSession]], error) {
			acc, err := d.access(ctx)
			if err != nil {
				return nil, err
			}
			q := conversation.BrainQuery{Operator: in.Operator, Operators: only(acc), Origin: in.Origin, Problems: in.Problems, Before: in.Before, Limit: in.Limit}
			if in.State != "" {
				open := in.State == "open"
				q.Open = &open
			}
			if in.Playground != "" {
				pg := in.Playground == "true"
				q.Playground = &pg
			}
			ss, next, err := conversation.BrainSessions(ctx, d.DB, q)
			if err != nil {
				return nil, fail(err)
			}
			return &body[list[conversation.BrainSession]]{list[conversation.BrainSession]{Items: ss, NextBefore: next}}, nil
		})
	type sessionIn struct {
		Thread string `path:"thread"`
	}
	huma.Register(a, op("brain-session", http.MethodGet, "/brain/sessions/{thread}",
		"One brain session with all its items (wakes, turns, tool calls, notes, problems) and, while it runs, its holds", tag),
		func(ctx context.Context, in *sessionIn) (*body[BrainSessionDetail], error) {
			acc, err := d.access(ctx)
			if err != nil {
				return nil, err
			}
			ss, _, err := conversation.BrainSessions(ctx, d.DB, conversation.BrainQuery{Thread: in.Thread, Operators: only(acc), Limit: 1})
			if err != nil {
				return nil, fail(err)
			}
			if len(ss) == 0 {
				return nil, fail(apperr.New(apperr.CodeNotFound, "no brain session %q", in.Thread))
			}
			out := BrainSessionDetail{Session: ss[0]}
			items, err := trace.List(ctx, d.DB, trace.Query{Trace: ss[0].Operator, Thread: in.Thread, Limit: maxItems + 1})
			if err != nil {
				return nil, fail(err)
			}
			if len(items) > maxItems {
				items, out.More = items[:maxItems], true
			}
			if items == nil {
				items = []trace.Item{}
			}
			out.Items = items
			if d.Live != nil {
				for _, b := range d.Live.Brains() {
					if b.Operator != ss[0].Operator {
						continue
					}
					for _, v := range b.Sessions {
						if v.Thread == in.Thread {
							out.Live = &v
						}
					}
				}
			}
			return &body[BrainSessionDetail]{out}, nil
		})
	type statsIn struct {
		Operator   string `query:"operator"`
		Hours      int    `query:"hours" minimum:"1" maximum:"720" default:"24" doc:"How far back, in hours"`
		Playground bool   `query:"playground" doc:"Include the playground's items"`
	}
	huma.Register(a, op("brain-stats", http.MethodGet, "/brain/stats",
		"What the brain did lately: sessions by origin, wakes, turns and their times, tools and their errors, problems", tag),
		func(ctx context.Context, in *statsIn) (*body[conversation.BrainStats], error) {
			acc, err := d.access(ctx)
			if err != nil {
				return nil, err
			}
			st, err := conversation.BrainStatsFor(ctx, d.DB, conversation.StatsQuery{Since: time.Now().Add(-time.Duration(in.Hours) * time.Hour),
				Operator: in.Operator, Operators: only(acc), Playground: in.Playground})
			if err != nil {
				return nil, fail(err)
			}
			return &body[conversation.BrainStats]{st}, nil
		})
	type wakeIn struct {
		Body struct {
			Operator string `json:"operator"`
			Thread   string `json:"thread,omitempty" doc:"A session's thread; empty starts a new session if a routine takes it"`
			Text     string `json:"text" minLength:"1"`
		}
	}
	huma.Register(a, op("wake-brain", http.MethodPost, "/brain/wake", "Send a live brain an outside system's message", tag),
		func(ctx context.Context, in *wakeIn) (*struct{}, error) {
			if d.Live == nil {
				return nil, fail(apperr.New(apperr.CodeUnavailable, "no live assistants: they run with a gateway (Telegram)"))
			}
			acc, err := d.access(ctx)
			if err != nil {
				return nil, err
			}
			if !acc.Sees(in.Body.Operator) {
				return nil, fail(errNotYours("operator", in.Body.Operator))
			}
			return nil, fail(d.Live.Wake(in.Body.Operator, in.Body.Thread, in.Body.Text))
		})
}

// BrainSessionDetail is a brain session with its items and, while it runs,
// its holds.
type BrainSessionDetail struct {
	Session conversation.BrainSession `json:"session"`
	Items   []trace.Item              `json:"items"`
	// More says there are more items than shown.
	More bool `json:"more,omitempty"`
	// Live is the running session's holds: subscriptions, watches, timers,
	// its question and workers.
	Live *brain.SessionView `json:"live,omitempty"`
}
