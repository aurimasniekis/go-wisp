// Package auditlog keeps the console's audit log (docs/console.md, "Audit"):
// a tamper-evident hash chain (go-x auditchain) in the main database, with
// event details sealed by the keyring's audit purpose. Sign-in events come
// from go-x auth/webapi; every write through the API and Terralink is
// recorded by Request, with who, what, the outcome and the request.
package auditlog

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strings"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/auditchain"
	"github.com/aurimasniekis/go-x/auth/webapi"
	"github.com/aurimasniekis/go-x/httpmw"

	"github.com/aurimasniekis/go-wisp/internal/store"
)

// Log is the audit log: the chain and the recorder that writes to it.
type Log struct {
	Chain *auditchain.Store
	Rec   *audit.Recorder
	db    *store.DB
}

// Open opens the log in db; seal seals event details (nil stores them as
// JSON). A log of wisp 0.3.0 or earlier is converted first (convert.go), which
// can take a while; log says how far it is (nil logs nothing).
func Open(ctx context.Context, db *store.DB, seal auditchain.Sealer, log *slog.Logger) (*Log, error) {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	opts := []auditchain.Option{auditchain.WithUseNumber()}
	if seal != nil {
		opts = append(opts, auditchain.WithSealer(seal))
	}
	c, err := auditchain.New(ctx, db.DB, opts...)
	if err != nil {
		return nil, err
	}
	if err := convert(ctx, db, c, seal, log); err != nil {
		return nil, err
	}
	l := &Log{Chain: c, Rec: audit.New(c), db: db}
	l.warnDamaged(ctx, log)
	return l, nil
}

// warnDamaged says at every start that the log was damaged before the
// upgrade, from what the conversion recorded. The kept old log is not walked
// here: the check on the Audit page does that.
func (l *Log) warnDamaged(ctx context.Context, log *slog.Logger) {
	switch b, err := l.BeforeUpgrade(ctx); {
	case err != nil:
		log.WarnContext(ctx, "audit log: can't read what the log was like before the upgrade", "err", err)
	case b != nil && !b.OK:
		log.WarnContext(ctx, "audit log: the log was damaged before the upgrade; the Audit page shows this with every check", "problem", b.Problem)
	}
}

// Recorder returns the log's recorder; nil for a nil log, which records
// nothing.
func (l *Log) Recorder() *audit.Recorder {
	if l == nil {
		return nil
	}
	return l.Rec
}

// Write is one write request to record.
type Write struct {
	// Action is "<via>.<operation>", such as "api.put-resource".
	Action string
	Target audit.Target
	Status int
	// Details go beside the request's method, path and status.
	Details map[string]any
}

// Request records a write request after it was answered: the caller (from
// the request's principal), the action and target, the outcome from the
// status, and the request's address, agent and id. Bodies are never
// recorded: they may hold secrets.
func (l *Log) Request(r *http.Request, via string, w Write) {
	if l == nil {
		return
	}
	ctx := r.Context()
	e := audit.Event{Action: w.Action, Target: w.Target, Outcome: Outcome(w.Status), Actor: Actor(ctx),
		Meta:    audit.Meta{RequestID: httpmw.RequestIDFrom(ctx), IP: clientIP(r), UserAgent: r.UserAgent(), Via: via},
		Details: map[string]any{"method": r.Method, "path": r.URL.Path, "status": w.Status}}
	for k, v := range w.Details {
		e.Details[k] = v
	}
	if e.Outcome != audit.OutcomeSuccess {
		e.Reason = http.StatusText(w.Status)
	}
	// The request is answered: its own cancellation must not lose the event.
	_ = l.Rec.Record(context.WithoutCancel(ctx), e)
}

// Outcome maps an HTTP status to an audit outcome.
func Outcome(status int) audit.Outcome {
	switch {
	case status < 400:
		return audit.OutcomeSuccess
	case status == http.StatusUnauthorized || status == http.StatusForbidden || status == http.StatusTooManyRequests:
		return audit.OutcomeDenied
	default:
		return audit.OutcomeFailure
	}
}

// Actor is the request's caller: an account, or an account's token.
func Actor(ctx context.Context) audit.Actor {
	p, ok := webapi.PrincipalFrom(ctx)
	if !ok {
		return audit.Actor{Kind: audit.KindAnonymous}
	}
	a := audit.Actor{Kind: audit.KindUser, ID: p.UserID, Name: p.Username}
	if p.FromToken() {
		a.Kind, a.Via, a.Run = audit.KindToken, "api_token", p.TokenID
	}
	return a
}

func clientIP(r *http.Request) netip.Addr {
	if ip := httpmw.ClientIPFrom(r.Context()); ip.IsValid() {
		return ip
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip, _ := netip.ParseAddr(host)
	return ip.Unmap()
}

// Target names what a request under prefix is about: its first segment
// (the area, such as config) and the rest ("operator/me").
func Target(prefix, path string) audit.Target {
	rest := strings.Trim(strings.TrimPrefix(path, prefix), "/")
	kind, id, _ := strings.Cut(rest, "/")
	return audit.Target{Kind: kind, ID: id}
}

// Middleware records every request but GET and HEAD that next answers,
// as "<via>.<method>" (Terralink's writes).
func (l *Log) Middleware(via, prefix string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if l == nil || r.Method == http.MethodGet || r.Method == http.MethodHead {
				next.ServeHTTP(w, r)
				return
			}
			sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
			next.ServeHTTP(sw, r)
			l.Request(r, via, Write{Action: via + "." + strings.ToLower(r.Method), Target: Target(prefix, r.URL.Path), Status: sw.status})
		})
	}
}

type statusWriter struct {
	http.ResponseWriter
	status int
	wrote  bool
}

func (w *statusWriter) WriteHeader(code int) {
	if !w.wrote {
		w.status, w.wrote = code, true
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	w.wrote = true
	return w.ResponseWriter.Write(b)
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
