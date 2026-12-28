package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/auditchain"
	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/aurimasniekis/go-wisp/internal/auditlog"
)

var errNoAudit = apperr.New(apperr.CodeUnavailable, "the audit log is off on this server")

// unaudited are writes too frequent to record one by one: keystrokes into
// a taken-over terminal (the takeover and handback are recorded), the iOS
// app's read marker, which comes with every glance at the phone, and its check
// before an upload, which changes nothing.
var unaudited = map[string]bool{"worker-input": true, "read-app-chat": true, "check-app-upload": true}

// auditWrites records every API request but GET and HEAD, as
// "api.<operation id>", once it is answered.
func (d *Deps) auditWrites(ctx huma.Context, next func(huma.Context)) {
	next(ctx)
	if d.Audit == nil || ctx.Method() == http.MethodGet || ctx.Method() == http.MethodHead || unaudited[ctx.Operation().OperationID] {
		return
	}
	r, _ := humago.Unwrap(ctx)
	status := ctx.Status()
	if status == 0 {
		status = http.StatusOK
	}
	d.Audit.Request(r, "api", auditlog.Write{Action: "api." + ctx.Operation().OperationID, Target: auditlog.Target(Prefix, r.URL.Path), Status: status, Details: detailsOf(ctx.Context())})
}

type auditDetails struct{}

// withAuditDetails gives each request a place for auditDetail. It goes around
// routeTimes, which must see the request that a handler reads: the files of an
// upload are cleaned up through it.
func withAuditDetails(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), auditDetails{}, map[string]any{})))
	})
}

func detailsOf(ctx context.Context) map[string]any {
	m, _ := ctx.Value(auditDetails{}).(map[string]any)
	return m
}

// auditDetail adds a detail to the event of the request that ctx belongs to:
// what it did beyond its name. Never anything from its body.
func auditDetail(ctx context.Context, key string, value any) {
	if m := detailsOf(ctx); m != nil {
		m[key] = value
	}
}

// AuditEvent is an audit log event as the console shows it.
type AuditEvent struct {
	Seq     int64          `json:"seq"`
	ID      string         `json:"id"`
	Time    time.Time      `json:"time"`
	Action  string         `json:"action"`
	Outcome string         `json:"outcome"`
	Reason  string         `json:"reason,omitempty"`
	Actor   audit.Actor    `json:"actor"`
	Target  audit.Target   `json:"target"`
	IP      string         `json:"ip,omitempty"`
	Agent   string         `json:"user_agent,omitempty"`
	Request string         `json:"request_id,omitempty"`
	Via     string         `json:"via,omitempty"`
	Details map[string]any `json:"details,omitempty"`
	// Unreadable says the details could not be opened (a lost key).
	Unreadable bool `json:"unreadable,omitempty"`
}

// AuditCheck is the result of a walk of the audit log's chain.
type AuditCheck struct {
	auditchain.Result
	// BeforeUpgrade comes with every check: the chain itself is intact also
	// when it was made from a damaged log.
	BeforeUpgrade *auditlog.BeforeUpgrade `json:"before_upgrade,omitempty" doc:"The check of the log of wisp 0.3.0 or earlier, made when it was converted to this chain; absent when there was none"`
}

func registerAudit(a huma.API, d *Deps) {
	tag := "Audit"
	type listIn struct {
		Action     string `query:"action" doc:"One action, such as api.put-resource or user.login"`
		Actor      string `query:"actor" doc:"An actor's id (an account id)"`
		Outcome    string `query:"outcome" enum:"success,failure,denied,"`
		TargetKind string `query:"target_kind"`
		TargetID   string `query:"target_id"`
		Before     string `query:"before" doc:"next_before of the previous page"`
		Limit      int    `query:"limit" minimum:"1" maximum:"500" default:"100"`
	}
	huma.Register(a, op("list-audit", http.MethodGet, "/audit", "The audit log, newest first", tag),
		func(ctx context.Context, in *listIn) (*body[list[AuditEvent]], error) {
			if d.Audit == nil {
				return nil, fail(errNoAudit)
			}
			if in.Limit == 0 {
				in.Limit = 100
			}
			page, err := d.Audit.Chain.List(ctx, auditchain.ListOptions{Action: in.Action, ActorID: in.Actor, Outcome: audit.Outcome(in.Outcome),
				TargetKind: in.TargetKind, TargetID: in.TargetID, Limit: in.Limit, Cursor: in.Before})
			if errors.Is(err, auditchain.ErrInvalidCursor) {
				return nil, fail(apperr.New(apperr.CodeInvalid, "before: not a page cursor"))
			}
			if err != nil {
				return nil, fail(err)
			}
			out := list[AuditEvent]{Items: []AuditEvent{}, NextBefore: page.NextCursor}
			for _, r := range page.Records {
				out.Items = append(out.Items, eventOf(r))
			}
			return &body[list[AuditEvent]]{out}, nil
		})
	huma.Register(a, op("verify-audit", http.MethodGet, "/audit/verify",
		"Check the audit log's hash chain: whether any stored event was edited, removed or reordered", tag),
		func(ctx context.Context, _ *struct{}) (*body[AuditCheck], error) {
			if d.Audit == nil {
				return nil, fail(errNoAudit)
			}
			res, err := d.Audit.Chain.Verify(ctx)
			if err != nil {
				return nil, fail(err)
			}
			before, err := d.Audit.BeforeUpgrade(ctx)
			if err != nil {
				return nil, fail(err)
			}
			if err := d.Audit.CheckArchive(ctx, before); err != nil {
				return nil, fail(err)
			}
			return &body[AuditCheck]{AuditCheck{Result: res, BeforeUpgrade: before}}, nil
		})
}

func eventOf(r auditchain.Record) AuditEvent {
	e := r.Event
	out := AuditEvent{Seq: r.Seq, ID: e.ID, Time: e.Time, Action: e.Action, Outcome: string(e.Outcome), Reason: e.Reason, Actor: e.Actor,
		Target: e.Target, Agent: e.Meta.UserAgent, Request: e.Meta.RequestID, Via: e.Meta.Via, Details: e.Details, Unreadable: r.Err != nil}
	if e.Meta.IP.IsValid() {
		out.IP = e.Meta.IP.String()
	}
	return out
}
