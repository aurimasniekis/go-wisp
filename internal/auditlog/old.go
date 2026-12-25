package auditlog

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"hash"
	"math"
	"strconv"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/auditchain"
)

// The audit log as go-x auditchain 0.1.0 kept it, up to wisp 0.3.0: a frozen
// copy of its row, its hash and its walk of the chain. A program can't import
// two versions of a module, and this one must not change with it.
const (
	oldEvents = "auditchain_events"
	oldPrune  = "auditchain_prune"

	oldHashDomain = "go-x/auditchain/v1"
	oldPage       = 1000
)

// oldSource names the tables an old log is read from: its own up to the
// conversion, the archive's after it.
type oldSource struct{ events, prune string }

var (
	liveOld     = oldSource{oldEvents, oldPrune}
	archivedOld = oldSource{archiveEvents, archivePrune}
)

const oldEventsTable = `CREATE TABLE auditchain_events (
	seq INTEGER PRIMARY KEY,
	id TEXT NOT NULL UNIQUE,
	at INTEGER NOT NULL,
	action TEXT NOT NULL,
	outcome TEXT NOT NULL,
	reason TEXT NOT NULL,
	actor_kind TEXT NOT NULL,
	actor_id TEXT NOT NULL,
	actor_name TEXT NOT NULL,
	actor_via TEXT NOT NULL,
	actor_run TEXT NOT NULL,
	actor_channel TEXT NOT NULL,
	target_kind TEXT NOT NULL,
	target_id TEXT NOT NULL,
	target_name TEXT NOT NULL,
	request_id TEXT NOT NULL,
	correlation_id TEXT NOT NULL,
	ip TEXT NOT NULL,
	user_agent TEXT NOT NULL,
	via TEXT NOT NULL,
	details TEXT NOT NULL,
	sealed BLOB NOT NULL,
	prev_hash BLOB NOT NULL,
	hash BLOB NOT NULL
)`

const oldPruneTable = `CREATE TABLE auditchain_prune (
	id INTEGER PRIMARY KEY CHECK (id = 1),
	through_seq INTEGER NOT NULL,
	through_hash BLOB NOT NULL,
	through_at INTEGER NOT NULL,
	pruned INTEGER NOT NULL
)`

// oldRow is one stored event exactly as it was hashed. Its time is in
// microseconds.
type oldRow struct {
	seq, at                                 int64
	id, action, outcome, reason             string
	actorKind, actorID, actorName           string
	actorVia, actorRun, actorChannel        string
	targetKind, targetID, targetName        string
	requestID, correlationID, ip, userAgent string
	via                                     string
	details                                 string
	sealed, prevHash, hash                  []byte

	// damaged says that a column holds a value of another type, which 0.1.0
	// could not read at all. Only seq and raw, the other values as they
	// are, are set then.
	damaged bool
	raw     []byte
}

// addTo adds everything r holds to h, the digest of the old log.
func (r *oldRow) addTo(h hash.Hash) {
	field := func(b []byte) {
		var l [8]byte
		binary.BigEndian.PutUint64(l[:], uint64(len(b)))
		h.Write(l[:])
		h.Write(b)
	}
	field([]byte(strconv.FormatInt(r.seq, 10)))
	if r.damaged {
		field(r.raw)
		return
	}
	field(r.compute(r.prevHash))
	field(r.prevHash)
	field(r.hash)
}

// addPrune adds every row of the old prune table to h, after the events. The
// mark in front is a length no field can have, so no event reads as a row of
// this table or the other way round.
func addPrune(ctx context.Context, q audit.Querier, src oldSource, h hash.Hash) error {
	h.Write(binary.BigEndian.AppendUint64(nil, math.MaxUint64))
	rows, err := q.QueryContext(ctx, "SELECT id, through_seq, through_hash, through_at, pruned FROM "+src.prune+" ORDER BY 1, 2, 3, 4, 5")
	if err != nil {
		return fmt.Errorf("read the old prune table: %w", err)
	}
	defer rows.Close()
	var v [5]any
	for rows.Next() {
		if err := rows.Scan(&v[0], &v[1], &v[2], &v[3], &v[4]); err != nil {
			return fmt.Errorf("read the old prune table: %w", err)
		}
		row := fmt.Appendf(nil, "%#v", v)
		h.Write(binary.BigEndian.AppendUint64(nil, uint64(len(row))))
		h.Write(row)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the old prune table: %w", err)
	}
	return nil
}

const oldColumns = "seq, id, at, action, outcome, reason, actor_kind, actor_id, actor_name, actor_via, actor_run, actor_channel, " +
	"target_kind, target_id, target_name, request_id, correlation_id, ip, user_agent, via, details, sealed, prev_hash, hash"

func (r *oldRow) dest() []any {
	return []any{
		&r.seq, &r.id, &r.at, &r.action, &r.outcome, &r.reason, &r.actorKind, &r.actorID, &r.actorName,
		&r.actorVia, &r.actorRun, &r.actorChannel, &r.targetKind, &r.targetID, &r.targetName, &r.requestID,
		&r.correlationID, &r.ip, &r.userAgent, &r.via, &r.details, &r.sealed, &r.prevHash, &r.hash,
	}
}

func (r *oldRow) compute(prev []byte) []byte {
	h := sha256.New()
	field := func(b []byte) {
		var l [8]byte
		binary.BigEndian.PutUint64(l[:], uint64(len(b)))
		h.Write(l[:])
		h.Write(b)
	}
	num := func(n int64) {
		var b [8]byte
		binary.BigEndian.PutUint64(b[:], uint64(n))
		field(b[:])
	}
	h.Write(prev)
	field([]byte(oldHashDomain))
	num(r.seq)
	num(r.at)
	for _, s := range []string{
		r.id, r.action, r.outcome, r.reason, r.actorKind, r.actorID, r.actorName,
		r.actorVia, r.actorRun, r.actorChannel, r.targetKind, r.targetID, r.targetName, r.requestID,
		r.correlationID, r.ip, r.userAgent, r.via, r.details,
	} {
		field([]byte(s))
	}
	field(r.sealed)
	return h.Sum(nil)
}

// scanOr scans the current row into dest. When a value doesn't fit its
// destination it says so and scans the row into anything instead, so that a
// damaged row is told from a database that can't be read.
func scanOr(rows *sql.Rows, dest []any) (raw []any, damaged bool, err error) {
	if rows.Scan(dest...) == nil {
		return nil, false, nil
	}
	raw = make([]any, len(dest))
	ptrs := make([]any, len(dest))
	for i := range raw {
		ptrs[i] = &raw[i]
	}
	if err := rows.Scan(ptrs...); err != nil {
		return nil, false, err
	}
	return raw, true, nil
}

// oldRows reads the next events in the chain's order, at most oldPage.
// after is the last one read, nil at the start: a changed database can hold
// any number, also below 1.
func oldRows(ctx context.Context, q audit.Querier, src oldSource, after *int64) ([]oldRow, error) {
	where, args := "", []any{}
	if after != nil {
		where, args = " WHERE seq > ?", []any{*after}
	}
	rows, err := q.QueryContext(ctx, "SELECT "+oldColumns+" FROM "+src.events+where+" ORDER BY seq LIMIT ?", append(args, oldPage)...)
	if err != nil {
		return nil, fmt.Errorf("read the old events: %w", err)
	}
	defer rows.Close()
	var out []oldRow
	for rows.Next() {
		var r oldRow
		raw, damaged, err := scanOr(rows, r.dest())
		if err != nil {
			return nil, fmt.Errorf("read the old events: %w", err)
		}
		if damaged {
			seq, ok := raw[0].(int64) // the row's number in SQLite: always an integer
			if !ok {
				return nil, fmt.Errorf("read the old events: an event's number is a %T", raw[0])
			}
			r = oldRow{seq: seq, damaged: true, raw: fmt.Appendf(nil, "%#v", raw[1:])}
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the old events: %w", err)
	}
	return out, nil
}

// oldAnchor is the mark a prune left: every event up to seq was deleted.
type oldAnchor struct {
	seq     int64
	hash    []byte
	found   bool
	damaged bool
}

func readOldAnchor(ctx context.Context, q audit.Querier, src oldSource) (oldAnchor, error) {
	rows, err := q.QueryContext(ctx, "SELECT through_seq, through_hash, through_at, pruned FROM "+src.prune+" WHERE id = 1")
	if err != nil {
		return oldAnchor{}, fmt.Errorf("read the old prune anchor: %w", err)
	}
	defer rows.Close()
	var a oldAnchor
	if rows.Next() {
		var at, count int64
		a.found = true
		if _, a.damaged, err = scanOr(rows, []any{&a.seq, &a.hash, &at, &count}); err != nil {
			return oldAnchor{}, fmt.Errorf("read the old prune anchor: %w", err)
		}
	}
	if err := rows.Err(); err != nil {
		return oldAnchor{}, fmt.Errorf("read the old prune anchor: %w", err)
	}
	return a, nil
}

// verifyOld walks the old chain as auditchain 0.1.0 did and returns what it
// returned. Where that failed on a value it could not read, the result says
// so instead.
func verifyOld(ctx context.Context, q audit.Querier, src oldSource) (auditchain.Result, error) {
	res := auditchain.Result{OK: true}
	fail := func(seq int64, problem string) (auditchain.Result, error) {
		res.OK, res.BrokenAt, res.Problem = false, seq, problem
		res.HeadSeq, res.HeadHash = 0, nil
		return res, nil
	}
	prev, expect := make([]byte, sha256.Size), int64(1)
	a, err := readOldAnchor(ctx, q, src)
	if err != nil {
		return auditchain.Result{}, err
	}
	if a.damaged {
		return fail(0, "the prune anchor can't be read")
	}
	if a.found {
		prev, expect, res.PrunedThrough = a.hash, a.seq+1, a.seq
	}
	after := res.PrunedThrough
	attested := !a.found
	wantID, wantName := strconv.FormatInt(a.seq, 10), hex.EncodeToString(a.hash)
	for {
		batch, err := oldRows(ctx, q, src, &after)
		if err != nil {
			return auditchain.Result{}, err
		}
		for i := range batch {
			r := &batch[i]
			res.Events++
			switch {
			case r.damaged:
				return fail(r.seq, "the event can't be read (event modified)")
			case r.seq != expect:
				return fail(r.seq, fmt.Sprintf("sequence gap: expected %d, found %d (events deleted or renumbered)", expect, r.seq))
			case !bytes.Equal(r.prevHash, prev):
				return fail(r.seq, "previous hash does not match the event before (events reordered or deleted)")
			case !bytes.Equal(r.hash, r.compute(prev)):
				return fail(r.seq, "hash mismatch (event modified)")
			}
			if a.found && !attested && r.action == auditchain.ActionPruned && r.targetID == wantID && r.targetName == wantName {
				attested = true
			}
			prev, after, res.HeadSeq = r.hash, r.seq, r.seq
			expect++
		}
		if len(batch) < oldPage {
			break
		}
	}
	if !attested {
		return fail(a.seq, "prune anchor is not backed by a retained "+auditchain.ActionPruned+" event (anchor forged or its event deleted)")
	}
	if res.HeadSeq > 0 {
		res.HeadHash = prev
	}
	return res, nil
}
