package auditlog

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"log/slog"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/auditchain"
	"github.com/aurimasniekis/go-x/keyring"
	"github.com/aurimasniekis/go-x/sqlitedb"

	"github.com/aurimasniekis/go-wisp/internal/store"
)

const (
	// ActionConverted is the event that ends the conversion of an old log.
	// Its target is the old chain's head (the last number as the ID, the
	// hash in hex as the name), its outcome says whether the old log was
	// intact and its reason what was wrong. These columns are hashed and
	// readable without the key.
	ActionConverted = "audit.converted"
	// ActionUnconverted takes the place of an old event that can't be kept
	// as it was. Its target ID is the old event's number.
	ActionUnconverted = "audit.unconverted"

	// The old tables stay under these names, as they were: the evidence.
	archiveEvents = "auditchain_events_v1"
	archivePrune  = "auditchain_prune_v1"

	progressEvery = 10_000
)

// errBothLogs can't come about through wisp, so nothing is merged or replaced.
var errBothLogs = errors.New("both the old and the converted log hold events; restore the backup or report this")

// BeforeUpgrade is what the old log was like when it was converted to the
// chain in use now. That chain is intact also when the old one was not.
type BeforeUpgrade struct {
	OK bool `json:"ok" doc:"Whether the old chain was intact and every event could be carried over"`
	// Events is 0 when the details can't be opened.
	Events   int64     `json:"events,omitempty" doc:"How many events the old log held"`
	HeadSeq  int64     `json:"head_seq,omitempty" doc:"The old log's last event"`
	HeadHash []byte    `json:"head_hash,omitempty" doc:"The hash of that event, as the check of the old log gave it"`
	Problem  string    `json:"problem,omitempty" doc:"What was wrong with the old log"`
	At       time.Time `json:"at,omitzero" doc:"When the log was converted"`
	// CheckArchive sets one of these two, or neither.
	ArchiveProblem   string `json:"archive_problem,omitempty" doc:"How the kept old log differs from what was converted: changed or missing. Absent when no difference was found"`
	ArchiveUnchecked string `json:"archive_unchecked,omitempty" doc:"Why the kept old log could not be checked, so it is not known whether it changed"`

	recorded bool   // the conversion's event is there to compare with
	digest   string // of every old row, empty when the details can't be opened
}

// conversion is one attempt to convert the old log.
type conversion struct {
	chain *auditchain.Store
	seal  auditchain.Sealer
	log   *slog.Logger

	total, done             int64
	unreadable, unconverted int64
	below                   int64 // events numbered below 1
	headSeq                 int64
	headHash                []byte
	digest                  hash.Hash // of every old row, of both tables
	problems                []string
}

// database is what the conversion needs of the store.
type database interface {
	Tx(ctx context.Context, name string, fn func(*store.Tx) error) error
	Read() *sql.DB
}

// convert moves a log of auditchain 0.1.0 into the chain: it checks the old
// one, appends every event again in order, keeps the old tables under other
// names and records what it found, all in one transaction. The old tables'
// own names are the sign that it is still to do. It needs the sealer, as the
// details are sealed to their place, so it is no migration.
func convert(ctx context.Context, db database, chain *auditchain.Store, seal auditchain.Sealer, log *slog.Logger) error {
	var c *conversion
	err := db.Tx(ctx, "auditlog.convert", func(tx *store.Tx) error {
		c = nil // Tx runs this again when the database is busy
		have, err := tables(ctx, tx)
		if err != nil || !have[oldEvents] && !have[oldPrune] {
			return err
		}
		var used bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM audit_events) OR EXISTS (SELECT 1 FROM audit_prune)").Scan(&used); err != nil {
			return err
		}
		if used || have[archiveEvents] || have[archivePrune] {
			return errBothLogs
		}
		n := &conversion{chain: chain, seal: seal, log: log, digest: sha256.New()}
		if err := n.run(ctx, tx, have); err != nil {
			return err
		}
		c = n
		return nil
	})
	switch {
	case errors.Is(err, errBothLogs):
		return fmt.Errorf("audit log: %w", err)
	case err != nil:
		return failed(ctx, db, err)
	case c == nil:
		return nil
	}
	log.InfoContext(ctx, "audit log: converted", "events", c.done, "old_head_seq", c.headSeq, "old_head_hash", base64.StdEncoding.EncodeToString(c.headHash))
	return nil
}

// failed says what err left behind. A commit can end with an error, such as
// a stop's, and still have happened, so the database is asked.
func failed(ctx context.Context, db database, err error) error {
	have, terr := tables(context.WithoutCancel(ctx), db.Read())
	switch {
	case terr != nil:
		return fmt.Errorf("audit log: convert the old log (whether it was converted can't be read: %w): %w", terr, err)
	case have[oldEvents] || have[oldPrune]:
		return fmt.Errorf("audit log: convert the old log (it is unchanged, the next start tries again): %w", err)
	case have[archiveEvents] || have[archivePrune]:
		return fmt.Errorf("audit log: the old log is converted, but the start stops: %w", err)
	}
	return fmt.Errorf("audit log: %w", err)
}

// tables says which of the old tables and the archive's exist.
func tables(ctx context.Context, q audit.Querier) (map[string]bool, error) {
	rows, err := q.QueryContext(ctx, "SELECT name FROM sqlite_schema WHERE type = 'table' AND name IN (?, ?, ?, ?)", oldEvents, oldPrune, archiveEvents, archivePrune)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	have := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		have[name] = true
	}
	return have, rows.Err()
}

func (c *conversion) run(ctx context.Context, tx *store.Tx, have map[string]bool) error {
	// 0.1.0 made both tables at every start: one that is gone was removed.
	for _, t := range []struct{ name, sql string }{{oldEvents, oldEventsTable}, {oldPrune, oldPruneTable}} {
		if have[t.name] {
			continue
		}
		c.problems = append(c.problems, "the table "+t.name+" was missing")
		if _, err := tx.ExecContext(ctx, t.sql); err != nil {
			return err
		}
	}
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+oldEvents).Scan(&c.total); err != nil {
		return err
	}
	c.log.InfoContext(ctx, "audit log: converting to the new chain", "events", c.total)
	res, err := verifyOld(ctx, tx, liveOld)
	if err != nil {
		return err
	}
	if !res.OK {
		c.problems = append(c.problems, chainProblem(res))
	}
	if res.PrunedThrough != 0 {
		c.problems = append(c.problems, fmt.Sprintf("the events up to %d were pruned, which wisp never did", res.PrunedThrough))
	}

	var after *int64
	for {
		rows, err := oldRows(ctx, tx, liveOld, after)
		if err != nil {
			return err
		}
		for i := range rows {
			if err := c.carry(ctx, tx, &rows[i]); err != nil {
				return fmt.Errorf("event %d: %w", rows[i].seq, err)
			}
			if c.done%progressEvery == 0 {
				c.log.InfoContext(ctx, "audit log: converting", "done", c.done, "events", c.total)
			}
		}
		if len(rows) < oldPage {
			break
		}
		after = &rows[len(rows)-1].seq
	}
	var stored int64
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM audit_events").Scan(&stored); err != nil {
		return err
	}
	if stored != c.total || c.done != c.total {
		return fmt.Errorf("%d of %d events were carried over", stored, c.total)
	}

	if err := addPrune(ctx, tx, liveOld, c.digest); err != nil {
		return err
	}
	for _, t := range [][2]string{{oldEvents, archiveEvents}, {oldPrune, archivePrune}} {
		if _, err := tx.ExecContext(ctx, "ALTER TABLE "+t[0]+" RENAME TO "+t[1]); err != nil {
			return err
		}
	}
	return c.record(ctx, tx)
}

// carry appends one old event to the new chain.
func (c *conversion) carry(ctx context.Context, tx *store.Tx, r *oldRow) error {
	c.done++
	c.headSeq, c.headHash = r.seq, r.hash
	r.addTo(c.digest)
	if r.seq < 1 {
		c.below++
	}
	e, why := r.event()
	if why == "" {
		details, err := r.openDetails(c.seal)
		if err != nil {
			c.unreadable++
			details = map[string]any{"unreadable": true}
		}
		e.Details = details
		_, err = c.chain.Append(ctx, tx, e)
		switch {
		case err == nil:
			return nil
		case errors.Is(err, audit.ErrInvalidEvent), errors.Is(err, auditchain.ErrReservedAction), sqlitedb.IsConstraint(err):
			why = err.Error()
		default:
			return err
		}
	}
	c.unconverted++
	u := audit.Event{Action: ActionUnconverted, Outcome: audit.OutcomeFailure, Reason: why, Actor: upgradeActor(),
		Target: audit.Target{Kind: "audit", ID: strconv.FormatInt(r.seq, 10)}}
	if !r.damaged {
		u.Details = map[string]any{"id": r.id, "action": r.action}
		if at := time.UnixMicro(r.at).UTC(); validTime(at) {
			u.Time = at // listed where the event was
		}
	}
	_, err := c.chain.Append(ctx, tx, u)
	return err
}

// record appends the event that says what the old log was like.
func (c *conversion) record(ctx context.Context, tx *store.Tx) error {
	if c.below > 0 {
		c.problems = append(c.problems, count(c.below, "event")+" numbered below 1, which the check of the old chain skips")
	}
	if c.unreadable > 0 {
		c.problems = append(c.problems, "the details of "+count(c.unreadable, "event")+" could not be opened")
	}
	if c.unconverted > 0 {
		c.problems = append(c.problems, count(c.unconverted, "event")+" could not be carried over")
	}
	e := audit.Event{Action: ActionConverted, Outcome: audit.OutcomeSuccess, Reason: c.problem(), Actor: upgradeActor(),
		Target:  audit.Target{Kind: "audit", ID: strconv.FormatInt(c.headSeq, 10), Name: hex.EncodeToString(c.headHash)},
		Details: map[string]any{"events": c.total, "unreadable": c.unreadable, "unconverted": c.unconverted, "archive": hex.EncodeToString(c.digest.Sum(nil))}}
	if len(c.problems) > 0 {
		e.Outcome = audit.OutcomeFailure
	}
	_, err := c.chain.Append(ctx, tx, e)
	return err
}

func (c *conversion) problem() string { return strings.Join(c.problems, "; ") }

func upgradeActor() audit.Actor { return audit.Actor{Kind: audit.KindSystem, Name: "upgrade"} }

func count(n int64, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}

// validTime says whether the API can show t: JSON has no years past 9999.
func validTime(t time.Time) bool { return !t.IsZero() && t.Year() >= 1 && t.Year() <= 9999 }

// event returns r as an event without its details, or why it can't be kept
// as it was. What the new chain would change without a word counts too.
func (r *oldRow) event() (e audit.Event, why string) {
	if r.damaged {
		return e, "the event can't be read"
	}
	e = audit.Event{
		ID: r.id, Time: time.UnixMicro(r.at).UTC(), Action: r.action, Outcome: audit.Outcome(r.outcome), Reason: r.reason,
		Actor:  audit.Actor{Kind: r.actorKind, ID: r.actorID, Name: r.actorName, Via: r.actorVia, Run: r.actorRun, Channel: r.actorChannel},
		Target: audit.Target{Kind: r.targetKind, ID: r.targetID, Name: r.targetName},
		Meta:   audit.Meta{RequestID: r.requestID, CorrelationID: r.correlationID, UserAgent: r.userAgent, Via: r.via},
	}
	if r.id == "" {
		return e, "the event has no ID"
	}
	if r.action == ActionConverted || r.action == ActionUnconverted {
		return e, "the action " + r.action + " is reserved"
	}
	if !validTime(e.Time) {
		return e, "the event's time is out of range"
	}
	if r.ip != "" {
		ip, err := netip.ParseAddr(r.ip)
		if err != nil || ip.String() != r.ip {
			return e, "the event's address is not one"
		}
		e.Meta.IP = ip
	}
	return e, ""
}

// openDetails returns the details with their numbers as they were written:
// 0.1.0 read integers above 2^53 back rounded.
func (r *oldRow) openDetails(seal auditchain.Sealer) (map[string]any, error) {
	doc := []byte(r.details)
	if len(r.sealed) > 0 {
		if seal == nil {
			return nil, errors.New("no key")
		}
		var err error
		if doc, err = seal.Open(keyring.AAD("auditchain", "details", r.id, strconv.FormatInt(r.seq, 10)), r.sealed); err != nil {
			return nil, err
		}
	}
	if !json.Valid(doc) {
		return nil, errors.New("not JSON")
	}
	dec := json.NewDecoder(bytes.NewReader(doc))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		return nil, err
	}
	return m, nil
}

// BeforeUpgrade returns what the old log was like when it was converted, nil
// when this database never had one.
func (l *Log) BeforeUpgrade(ctx context.Context) (*BeforeUpgrade, error) {
	// The first one: old events with this action were not carried over.
	recs, err := l.Chain.Query(ctx, auditchain.Filter{Action: ActionConverted, Limit: 1})
	if err != nil {
		return nil, err
	}
	if len(recs) == 0 {
		have, err := tables(ctx, l.db.Read())
		if err != nil || !have[archiveEvents] && !have[archivePrune] {
			return nil, err
		}
		return &BeforeUpgrade{Problem: "the event " + ActionConverted + ", which says what the old log was like, is missing"}, nil
	}
	e := recs[0].Event
	b := &BeforeUpgrade{OK: e.Outcome == audit.OutcomeSuccess, Problem: e.Reason, At: e.Time, recorded: true}
	b.digest, _ = e.Details["archive"].(string)
	// Whoever changed these broke the new chain, and its check says so.
	b.HeadSeq, _ = strconv.ParseInt(e.Target.ID, 10, 64)
	b.HeadHash, _ = hex.DecodeString(e.Target.Name)
	if n, ok := e.Details["events"].(json.Number); ok {
		b.Events, _ = n.Int64()
	}
	return b, nil
}
