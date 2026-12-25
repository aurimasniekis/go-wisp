package auditlog

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/auditchain"
	"github.com/aurimasniekis/go-x/sqlitedb"

	"github.com/aurimasniekis/go-wisp/internal/store"
	"github.com/aurimasniekis/go-wisp/migrations"
)

// testdata holds old logs, written by a throwaway program with the code of
// auditchain 0.1.0: log.sql and pruned.sql are its tables with made-up events,
// events.json is what went into log.sql, and cases.json has changes to them
// with what 0.1.0's own Verify said about each. Do not make them again with
// newer code.

// gcm seals as the program that wrote the logs did, with its key.
type gcm struct{ cipher.AEAD }

func testSealer(key string) gcm {
	k := sha256.Sum256([]byte(key))
	b, _ := aes.NewCipher(k[:])
	g, _ := cipher.NewGCM(b)
	return gcm{g}
}

func (g gcm) Seal(aad, p []byte) ([]byte, error) {
	n := make([]byte, g.NonceSize())
	_, _ = rand.Read(n)
	return g.AEAD.Seal(n, n, p, aad), nil
}

func (g gcm) Open(aad, s []byte) ([]byte, error) {
	if len(s) < g.NonceSize() {
		return nil, errors.New("too short")
	}
	return g.AEAD.Open(nil, s[:g.NonceSize()], s[g.NonceSize():], aad)
}

const fixtureKey = "wisp-audit-fixture-key"

func testdata(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// oldLog returns a migrated database that holds an old log, changed by tamper.
func oldLog(t *testing.T, base, tamper string) *store.DB {
	t.Helper()
	db, err := store.Open(t.Context(), store.Options{Path: filepath.Join(t.TempDir(), "wisp.db"), Migrations: migrations.Main(), Extra: migrations.Go()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	exec(t, db, testdata(t, base+".sql")+tamper)
	return db
}

func exec(t *testing.T, db *store.DB, q string) {
	t.Helper()
	if err := db.Tx(t.Context(), "test", func(tx *store.Tx) error {
		_, err := tx.ExecContext(t.Context(), q)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// dump returns the audit tables with their definitions and every value with
// its type, the archive under the old tables' names.
func dump(t *testing.T, db *store.DB) map[string][]string {
	t.Helper()
	ctx := t.Context()
	lines := func(q string) (out []string) {
		rows, err := db.Read().QueryContext(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				t.Fatal(err)
			}
			out = append(out, s)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return out
	}
	out := map[string][]string{}
	for _, table := range lines("SELECT name FROM sqlite_schema WHERE type = 'table' AND (name LIKE 'audit%')") {
		var vals []string
		for _, c := range lines("SELECT name FROM pragma_table_info('" + table + "')") {
			vals = append(vals, "typeof("+c+") || ' ' || quote("+c+")")
		}
		name := strings.TrimSuffix(table, "_v1")
		def := lines("SELECT sql FROM sqlite_schema WHERE sql IS NOT NULL AND tbl_name = '" + table + "' ORDER BY type DESC, name")
		for i := range def {
			def[i] = strings.ReplaceAll(def[i], `"`+table+`"`, name)
		}
		out[table] = append(def, lines("SELECT v FROM (SELECT rowid AS n, "+strings.Join(vals, " || ',' || ")+" AS v FROM "+table+") ORDER BY n")...)
	}
	return out
}

// convertedLog checks what holds for every converted log and returns it with
// its events: the new chain verifies, the archive is the old log to the byte,
// every event is there once, and another start changes nothing.
func convertedLog(t *testing.T, db *store.DB, before map[string][]string, seal auditchain.Sealer) (*Log, []auditchain.Record) {
	t.Helper()
	ctx := t.Context()
	l, err := Open(ctx, db, seal, nil)
	if err != nil {
		t.Fatal(err)
	}
	after := dump(t, db)
	for _, name := range []string{oldEvents, oldPrune} {
		if after[name] != nil {
			t.Errorf("%s is still there", name)
		}
		if old, ok := before[name]; ok && !reflect.DeepEqual(after[name+"_v1"], old) {
			t.Errorf("the archive of %s: %d lines, had %d, or other values", name, len(after[name+"_v1"]), len(old))
		}
	}
	if res, err := l.Chain.Verify(ctx); err != nil || !res.OK {
		t.Errorf("the new chain: %+v %v", res, err)
	}
	recs, err := l.Chain.Query(ctx, auditchain.Filter{Limit: auditchain.MaxQueryLimit})
	if err != nil {
		t.Fatal(err)
	}
	last := recs[len(recs)-1].Event
	if last.Action != ActionConverted || last.Actor.Kind != audit.KindSystem {
		t.Errorf("the last event: %+v", last)
	}
	return l, recs
}

// TestVerifyOld: the frozen check says what auditchain 0.1.0 said.
func TestVerifyOld(t *testing.T) {
	for _, tt := range cases(t) {
		t.Run(tt.Name, func(t *testing.T) {
			t.Parallel()
			db := oldLog(t, tt.Base, tt.Tamper)
			var got auditchain.Result
			if err := db.ReadTx(t.Context(), "test", func(tx *store.Tx) (err error) {
				got, err = verifyOld(t.Context(), tx, liveOld)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if tt.Result == nil { // 0.1.0 failed, so it is not intact
				if got.OK || got.Problem == "" || tt.Error == "" {
					t.Errorf("got %+v, where 0.1.0 failed with %q", got, tt.Error)
				}
			} else if !reflect.DeepEqual(got, *tt.Result) {
				t.Errorf("got  %+v\nwant %+v", got, *tt.Result)
			}
		})
	}
}

type oldCase struct {
	Name, Base, Tamper, Error string
	Result                    *auditchain.Result
}

func cases(t *testing.T) (out []oldCase) {
	t.Helper()
	if err := json.Unmarshal([]byte(testdata(t, "cases.json")), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestConvert: every old log is converted, whatever is wrong with it, and
// says afterwards what was.
func TestConvert(t *testing.T) {
	const modified = "event 6: hash mismatch (event modified)"
	// What the converted log says was wrong, by case; nothing for a log that
	// was intact.
	want := map[string]string{
		"intact":                               "",
		"no events":                            "", // the chain alone can't show this, before or after
		"edited action":                        "event 7: hash mismatch (event modified)",
		"edited time":                          "event 3: hash mismatch (event modified)",
		"edited sealed details":                "event 4: hash mismatch (event modified); the details of 1 event could not be opened",
		"plain details beside sealed ones":     "event 4: hash mismatch (event modified)",
		"edited hash":                          "event 12: hash mismatch (event modified)",
		"deleted in the middle":                "event 6: sequence gap: expected 5, found 6 (events deleted or renumbered)",
		"deleted at the start":                 "event 3: sequence gap: expected 1, found 3 (events deleted or renumbered)",
		"deleted and renumbered":               "event 5: previous hash does not match the event before (events reordered or deleted); the details of 7 events could not be opened",
		"swapped":                              "event 6: previous hash does not match the event before (events reordered or deleted); the details of 2 events could not be opened",
		"number below 1":                       "1 event numbered below 1, which the check of the old chain skips; the details of 1 event could not be opened",
		"bad address":                          modified + "; 1 event could not be carried over",
		"no action":                            modified + "; 1 event could not be carried over",
		"no id":                                modified + "; 1 event could not be carried over",
		"reserved action":                      modified + "; 1 event could not be carried over",
		"time out of range":                    modified + "; 1 event could not be carried over",
		"unreadable row":                       "event 6: the event can't be read (event modified); 1 event could not be carried over",
		"forged anchor":                        "event 4: prune anchor is not backed by a retained audit.pruned event (anchor forged or its event deleted); the events up to 4 were pruned, which wisp never did",
		"unreadable anchor":                    "the prune anchor can't be read",
		"pruned":                               "the events up to 4 were pruned, which wisp never did; 1 event could not be carried over",
		"pruned, then edited":                  "event 9: hash mismatch (event modified); the events up to 4 were pruned, which wisp never did; 1 event could not be carried over",
		"pruned, its event deleted":            "event 4: prune anchor is not backed by a retained audit.pruned event (anchor forged or its event deleted); the events up to 4 were pruned, which wisp never did",
		"pruned, events back below the anchor": "the events up to 4 were pruned, which wisp never did; 1 event could not be carried over",
	}
	for _, tt := range cases(t) {
		t.Run(tt.Name, func(t *testing.T) {
			t.Parallel()
			problem, ok := want[tt.Name]
			if !ok {
				t.Fatal("no expectation for this case")
			}
			db := oldLog(t, tt.Base, tt.Tamper)
			before := dump(t, db)
			old := map[string]int64{}
			var head int64
			for _, line := range before[oldEvents] {
				var seq int64
				var id string
				if n, _ := fmt.Sscanf(line, "integer %d,text %s", &seq, &id); n == 2 {
					id, _, _ = strings.Cut(strings.TrimPrefix(id, "'"), "'")
					old[id], head = seq, seq
				}
			}

			var log bytes.Buffer
			l, err := Open(t.Context(), db, testSealer(fixtureKey), slog.New(slog.NewTextHandler(&log, nil)))
			if err != nil {
				t.Fatal(err)
			}
			first := dump(t, db)
			var again bytes.Buffer
			if _, err := Open(t.Context(), db, testSealer(fixtureKey), slog.New(slog.NewTextHandler(&again, nil))); err != nil {
				t.Fatal(err)
			}
			if warned := strings.Contains(again.String(), "level=WARN"); warned != (problem != "") {
				t.Errorf("the second start's log: %s", again.String())
			}
			_, recs := convertedLog(t, db, before, testSealer(fixtureKey)) // a second start
			if !reflect.DeepEqual(dump(t, db), first) {
				t.Error("the second start changed the log")
			}

			// Each old event is there once, itself or by its number.
			if len(recs) != len(old)+1 {
				t.Errorf("%d events from %d", len(recs), len(old))
			}
			for _, r := range recs[:len(recs)-1] {
				if r.Event.Action == ActionUnconverted {
					if r.Event.Reason == "" || r.Event.Outcome != audit.OutcomeFailure {
						t.Errorf("unconverted: %+v", r.Event)
					}
					for id, seq := range old {
						if fmt.Sprint(seq) == r.Event.Target.ID {
							delete(old, id)
						}
					}
					continue
				}
				if _, ok := old[r.Event.ID]; !ok {
					t.Errorf("%s was not there, or is there twice", r.Event.ID)
				}
				delete(old, r.Event.ID)
			}
			if len(old) != 0 {
				t.Errorf("lost: %v", old)
			}

			b, err := l.BeforeUpgrade(t.Context())
			if err != nil || b == nil {
				t.Fatal(b, err)
			}
			if b.OK != (problem == "") || b.Problem != problem || b.HeadSeq != head || b.Events != int64(len(recs)-1) {
				t.Errorf("before the upgrade: %+v\nwant %q", b, problem)
			}
			if tt.Result != nil && tt.Result.OK && tt.Result.HeadSeq == head && !bytes.Equal(b.HeadHash, tt.Result.HeadHash) {
				t.Errorf("the old head %x, 0.1.0 said %x", b.HeadHash, tt.Result.HeadHash)
			}
			if warned := strings.Contains(log.String(), "level=WARN"); warned != (problem != "") || !strings.Contains(log.String(), problem) {
				t.Errorf("log: %s", log.String())
			}
		})
	}
}

// sameEvents compares the converted events with what went into the old log.
func sameEvents(t *testing.T, recs []auditchain.Record) {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(testdata(t, "events.json")))
	dec.UseNumber()
	var want []audit.Event
	if err := dec.Decode(&want); err != nil {
		t.Fatal(err)
	}
	if len(recs) != len(want)+1 {
		t.Fatalf("%d events, want %d and one more", len(recs), len(want))
	}
	for i, w := range want {
		w.Time = w.Time.Truncate(time.Millisecond)
		g, _ := json.Marshal(recs[i].Event)
		e, _ := json.Marshal(w)
		if recs[i].Seq != int64(i+1) || recs[i].Err != nil || !bytes.Equal(g, e) {
			t.Errorf("event %d (%v):\n got %s\nwant %s", recs[i].Seq, recs[i].Err, g, e)
		}
	}
}

// TestConvertEvents: the events are the same in every field and detail, with
// large integers exact and times to the millisecond.
func TestConvertEvents(t *testing.T) {
	db := oldLog(t, "log", "")
	_, recs := convertedLog(t, db, dump(t, db), testSealer(fixtureKey))
	sameEvents(t, recs)
	if big := recs[3].Event.Details["big"]; big != json.Number("9007199254740993") {
		t.Errorf("a large integer: %v", big)
	}
}

// TestConvertWithoutKey: with another key the events stay, and say that
// their details can't be opened.
func TestConvertWithoutKey(t *testing.T) {
	db := oldLog(t, "log", "")
	l, recs := convertedLog(t, db, dump(t, db), testSealer("another"))
	for _, r := range recs[1:12] { // the first has no details
		if len(r.Event.Details) != 1 || r.Event.Details["unreadable"] != true {
			t.Errorf("event %d: %v", r.Seq, r.Event.Details)
		}
	}
	if b, err := l.BeforeUpgrade(t.Context()); err != nil || b.OK || b.Problem != "the details of 11 events could not be opened" {
		t.Errorf("%+v %v", b, err)
	}
}

// TestConvertMissingTable: a log whose events table was dropped, or whose
// record of the conversion was deleted, does not pass for a new one.
func TestConvertMissingTable(t *testing.T) {
	db := oldLog(t, "log", "DROP TABLE auditchain_events;")
	before := dump(t, db)
	l, _ := convertedLog(t, db, before, nil)
	if b, err := l.BeforeUpgrade(t.Context()); err != nil || b.OK || b.Problem != "the table auditchain_events was missing" {
		t.Errorf("%+v %v", b, err)
	}
	exec(t, db, "DELETE FROM audit_events")
	if b, err := l.BeforeUpgrade(t.Context()); err != nil || b == nil || b.OK || !strings.Contains(b.Problem, "is missing") {
		t.Errorf("without the record: %+v %v", b, err)
	}
}

func TestNewLogHasNoBefore(t *testing.T) {
	db, err := store.Open(t.Context(), store.Options{Path: filepath.Join(t.TempDir(), "wisp.db"), Migrations: migrations.Main(), Extra: migrations.Go()})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	l, err := Open(t.Context(), db, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if b, err := l.BeforeUpgrade(t.Context()); b != nil || err != nil {
		t.Errorf("%+v %v", b, err)
	}
	if len(dump(t, db)["audit_events"]) != 5 { // the table and its indexes
		t.Error("a new log holds events")
	}
}

// failingSealer returns err from the n-th Seal, once.
type failingSealer struct {
	gcm
	n   int
	err error
	do  func()
}

func (s *failingSealer) Seal(aad, p []byte) ([]byte, error) {
	if s.n--; s.n == 0 {
		if s.do != nil {
			s.do()
		}
		if s.err != nil {
			return nil, s.err
		}
	}
	return s.gcm.Seal(aad, p)
}

// busy returns SQLite's own error for a locked database.
func busy(t *testing.T) error {
	t.Helper()
	path := filepath.Join(t.TempDir(), "busy.db")
	var err error
	for range 2 {
		raw, oerr := sql.Open("sqlite", path)
		if oerr != nil {
			t.Fatal(oerr)
		}
		defer raw.Close()
		_, err = raw.ExecContext(t.Context(), "BEGIN IMMEDIATE")
	}
	if !sqlitedb.IsBusy(err) {
		t.Fatalf("not busy: %v", err)
	}
	return err
}

// TestConvertBusy: a busy database makes the transaction run again, with the
// same result.
func TestConvertBusy(t *testing.T) {
	for _, tt := range []struct{ name, tamper, problem string }{
		{name: "intact"},
		{"broken", "UPDATE auditchain_events SET ip = 'nowhere' WHERE seq = 2", "event 2: hash mismatch (event modified); 1 event could not be carried over"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			db := oldLog(t, "log", tt.tamper)
			before := dump(t, db)
			s := &failingSealer{gcm: testSealer(fixtureKey), n: 9, err: busy(t)}
			var log bytes.Buffer
			if _, err := Open(t.Context(), db, s, slog.New(slog.NewTextHandler(&log, nil))); err != nil {
				t.Fatal(err)
			}
			if n := strings.Count(log.String(), "converting to the new chain"); n != 2 {
				t.Fatalf("%d attempts, want 2", n)
			}
			l, recs := convertedLog(t, db, before, s)
			if tt.tamper == "" {
				sameEvents(t, recs)
			}
			if b, err := l.BeforeUpgrade(t.Context()); err != nil || b.Events != 12 || b.Problem != tt.problem || len(recs) != 13 {
				t.Errorf("%+v %v, %d events", b, err, len(recs))
			}
		})
	}
}

// TestConvertStops: an error or a cancelled start undoes the conversion, and
// the next one completes it.
func TestConvertStops(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	for _, tt := range []struct {
		name string
		s    *failingSealer
		want error
	}{
		{"a full disk", &failingSealer{gcm: testSealer(fixtureKey), n: 9, err: os.ErrDeadlineExceeded}, os.ErrDeadlineExceeded},
		{"at the last event", &failingSealer{gcm: testSealer(fixtureKey), n: 12, err: os.ErrDeadlineExceeded}, os.ErrDeadlineExceeded},
		{"cancelled", &failingSealer{gcm: testSealer(fixtureKey), n: 9, do: cancel}, context.Canceled},
	} {
		t.Run(tt.name, func(t *testing.T) {
			db := oldLog(t, "log", "")
			before := dump(t, db)
			if _, err := Open(ctx, db, tt.s, nil); !errors.Is(err, tt.want) || !strings.Contains(err.Error(), "it is unchanged") {
				t.Fatalf("err = %v, want %v", err, tt.want)
			}
			if !reflect.DeepEqual(dump(t, db), before) {
				t.Error("the failed conversion changed the log")
			}
			_, recs := convertedLog(t, db, before, testSealer(fixtureKey))
			sameEvents(t, recs)
		})
	}
}

// stoppedCommit commits and then ends with a stop's error, as SQLite can when
// the stop arrives during the commit.
type stoppedCommit struct {
	*store.DB
	stop context.CancelFunc
}

func (s stoppedCommit) Tx(ctx context.Context, name string, fn func(*store.Tx) error) error {
	if err := s.DB.Tx(ctx, name, fn); err != nil {
		return err
	}
	s.stop()
	return fmt.Errorf("commit: %w", ctx.Err())
}

// TestConvertStoppedAtCommit: a stop during the commit doesn't claim that
// the log is unchanged, and the next start still warns of the damage.
func TestConvertStoppedAtCommit(t *testing.T) {
	db := oldLog(t, "log", "UPDATE auditchain_events SET action = 'user.logout' WHERE seq = 7")
	before := dump(t, db)
	s := testSealer(fixtureKey)
	c, err := auditchain.New(t.Context(), db.DB, auditchain.WithUseNumber(), auditchain.WithSealer(s))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err = convert(ctx, stoppedCommit{db, cancel}, c, s, slog.New(slog.DiscardHandler))
	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "the old log is converted") || strings.Contains(err.Error(), "unchanged") {
		t.Fatalf("err = %v", err)
	}
	var log bytes.Buffer
	if _, err := Open(t.Context(), db, s, slog.New(slog.NewTextHandler(&log, nil))); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(log.String(), "level=WARN") || !strings.Contains(log.String(), "event 7: hash mismatch") {
		t.Errorf("the next start: %s", log.String())
	}
	convertedLog(t, db, before, s)
}

// TestCheckArchive: a change to the kept old log, and its loss, are found,
// also behind the event where an already damaged one fails its check.
func TestCheckArchive(t *testing.T) {
	const damaged = "UPDATE auditchain_events SET action = 'user.logout' WHERE seq = 7"
	for _, tt := range []struct {
		name, before, after, want string
		key                       string // fixtureKey when empty
		unchecked                 string
	}{
		{name: "intact"},
		{name: "damaged, unchanged since", before: damaged},
		{name: "a row that can't be read, unchanged since", before: "UPDATE auditchain_events SET outcome = x'00' WHERE seq = 6"},
		{name: "a missing table, unchanged since", before: "DROP TABLE auditchain_events"},
		{name: "edited", after: "UPDATE auditchain_events_v1 SET action = 'x' WHERE seq = 3", want: "event 3: hash mismatch (event modified)"},
		{name: "edited behind the damage", before: damaged, after: "UPDATE auditchain_events_v1 SET action = 'x' WHERE seq = 9", want: "its 12 events or its prune table are not the ones that were converted"},
		{name: "a prune mark added behind the damage", before: "DELETE FROM auditchain_events WHERE seq = 9",
			after: "INSERT INTO auditchain_prune_v1 SELECT 1, seq, hash, 0, 3 FROM auditchain_events_v1 WHERE seq = 3",
			want:  "its 11 events or its prune table are not the ones that were converted"},
		{name: "tail cut", after: "DELETE FROM auditchain_events_v1 WHERE seq = 12", want: "its last event is not the one that was converted"},
		{name: "cut behind the damage", before: damaged, after: "DELETE FROM auditchain_events_v1 WHERE seq = 12", want: "its last event is not the one that was converted"},
		{name: "events dropped", after: "DROP TABLE auditchain_events_v1", want: "the table auditchain_events_v1 is missing"},
		{name: "both dropped", after: "DROP TABLE auditchain_events_v1; DROP TABLE auditchain_prune_v1", want: "the table auditchain_events_v1 is missing"},
		{name: "another shape", after: "ALTER TABLE auditchain_events_v1 DROP COLUMN reason", unchecked: "read the old events: "},
		{name: "no key, tail cut", key: "another", after: "DELETE FROM auditchain_events_v1 WHERE seq = 12", want: "its last event is not the one that was converted"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			db := oldLog(t, "log", tt.before)
			key := tt.key
			if key == "" {
				key = fixtureKey
			}
			l, err := Open(t.Context(), db, testSealer(key), nil)
			if err != nil {
				t.Fatal(err)
			}
			if tt.after != "" {
				exec(t, db, tt.after)
			}
			b, err := l.BeforeUpgrade(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if err := l.CheckArchive(t.Context(), b); err != nil {
				t.Fatal(err)
			}
			if tt.want == "" && b.ArchiveProblem != "" || !strings.HasPrefix(b.ArchiveProblem, tt.want) {
				t.Errorf("%q, want %q", b.ArchiveProblem, tt.want)
			}
			if tt.unchecked == "" && b.ArchiveUnchecked != "" || !strings.HasPrefix(b.ArchiveUnchecked, tt.unchecked) {
				t.Errorf("unchecked %q, want %q", b.ArchiveUnchecked, tt.unchecked)
			}
		})
	}
}

// TestConvertRefuses: with events in both logs nothing is merged, replaced or
// changed.
func TestConvertRefuses(t *testing.T) {
	var tables []string // without the indexes, whose names the archive has
	for _, l := range strings.SplitAfter(testdata(t, "log.sql"), "\n") {
		if !strings.HasPrefix(l, "CREATE INDEX") {
			tables = append(tables, l)
		}
	}
	for name, prepare := range map[string]func(*testing.T) *store.DB{
		"events in the new log": func(t *testing.T) *store.DB {
			db := oldLog(t, "log", "")
			c, err := auditchain.New(t.Context(), db.DB)
			if err != nil {
				t.Fatal(err)
			}
			if err := c.Write(t.Context(), audit.Event{Action: "api.example"}); err != nil {
				t.Fatal(err)
			}
			return db
		},
		"an old log after the conversion": func(t *testing.T) *store.DB {
			db := oldLog(t, "log", "")
			if _, err := Open(t.Context(), db, testSealer(fixtureKey), nil); err != nil {
				t.Fatal(err)
			}
			exec(t, db, strings.Join(tables, ""))
			return db
		},
		"an archive": func(t *testing.T) *store.DB {
			return oldLog(t, "log", "CREATE TABLE auditchain_prune_v1 (x)")
		},
	} {
		t.Run(name, func(t *testing.T) {
			db := prepare(t)
			before := dump(t, db)
			_, err := Open(t.Context(), db, testSealer(fixtureKey), nil)
			if err == nil || err.Error() != "audit log: both the old and the converted log hold events; restore the backup or report this" {
				t.Errorf("err = %v", err)
			}
			if !reflect.DeepEqual(dump(t, db), before) {
				t.Error("the refused start changed the log")
			}
		})
	}
}
