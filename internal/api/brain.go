package api

import (
	"context"
	"net/http"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/danielgtaylor/huma/v2"

	"github.com/aurimasniekis/go-wisp/internal/conversation"
	"github.com/aurimasniekis/go-wisp/internal/live"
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
			q := conversation.BrainQuery{Operator: in.Operator, Operators: only(acc), Before: in.Before, Limit: in.Limit}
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
