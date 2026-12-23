package api

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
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
	d.Audit.Request(r, "api", auditlog.Write{Action: "api." + ctx.Operation().OperationID, Target: auditlog.Target(Prefix, r.URL.Path), Status: status})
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
			f := auditchain.Filter{Action: in.Action, ActorID: in.Actor, Outcome: audit.Outcome(in.Outcome),
				TargetKind: in.TargetKind, TargetID: in.TargetID, Newest: true, Limit: in.Limit + 1}
			var beforeSeq int64
			if in.Before != "" {
				seq, at, err := parseCursor(in.Before)
				if err != nil {
					return nil, fail(apperr.New(apperr.CodeInvalid, "before: %v", err))
				}
				// Events at the cursor's time may come before it in the chain:
				// query to just past it and drop what was already shown.
				beforeSeq, f.Until = seq, at.Add(time.Microsecond)
				f.Limit += 50
			}
			recs, err := d.Audit.Chain.Query(ctx, f)
			if err != nil {
				return nil, fail(err)
			}
			out := list[AuditEvent]{Items: []AuditEvent{}}
			for _, r := range recs {
				if beforeSeq > 0 && r.Seq >= beforeSeq {
					continue
				}
				if len(out.Items) == in.Limit {
					last := out.Items[len(out.Items)-1]
					out.NextBefore = fmt.Sprintf("%d:%d", last.Seq, last.Time.UnixMicro())
					break
				}
				out.Items = append(out.Items, eventOf(r))
			}
			return &body[list[AuditEvent]]{out}, nil
		})
	huma.Register(a, op("verify-audit", http.MethodGet, "/audit/verify",
		"Check the audit log's hash chain: whether any stored event was edited, removed or reordered", tag),
		func(ctx context.Context, _ *struct{}) (*body[auditchain.Result], error) {
			if d.Audit == nil {
				return nil, fail(errNoAudit)
			}
			res, err := d.Audit.Chain.Verify(ctx)
			return &body[auditchain.Result]{res}, fail(err)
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

func parseCursor(s string) (int64, time.Time, error) {
	a, b, ok := strings.Cut(s, ":")
	seq, err1 := strconv.ParseInt(a, 10, 64)
	us, err2 := strconv.ParseInt(b, 10, 64)
	if !ok || err1 != nil || err2 != nil || seq <= 0 {
		return 0, time.Time{}, fmt.Errorf("not a page cursor")
	}
	return seq, time.UnixMicro(us), nil
}
