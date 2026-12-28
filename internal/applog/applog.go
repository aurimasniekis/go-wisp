// Package applog is the iOS app's log (docs/ios-app.md, "The log"): per
// operator one row per message or attachment, with ids and times that only
// rise, and the events a phone resumes from after it was away.
//
// Whoever changes a row or a chat's read state writes the event in the same
// transaction, so an event exists exactly when its change does.
package applog

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strconv"
	"sync"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/store"
)

// QuickChat is the chat with the Front. Every operator has it.
const QuickChat = 1

// maxID is the highest id a row can have: the app keeps ids in 32 bits.
const maxID = math.MaxInt32

// Events are kept this long, and at most so many per operator. The newest
// always stays.
const (
	eventsFor = 30 * 24 * time.Hour
	eventsMax = 100_000 // of the chat
	eventsAll = 400_000 // those of inner rows counted
)

var (
	// ErrCursorExpired says that events after the cursor were pruned.
	ErrCursorExpired = errors.New("applog: the events after this cursor are gone")
	// ErrCursorUnknown says that this database never gave the cursor to this
	// operator: it is made up, another operator's, or from before a backup was
	// restored.
	ErrCursorUnknown = errors.New("applog: unknown cursor")
	// ErrNoChat says that the operator has no such chat.
	ErrNoChat = errors.New("applog: no such chat")
	// ErrNoRow says that the operator has no such row, or no longer.
	ErrNoRow = errors.New("applog: no such row")
	// ErrFull says that the operator's ids are used up.
	ErrFull = errors.New("applog: no ids left")
	// ErrFileGone says that the file of a send was deleted.
	ErrFileGone = errors.New("applog: the file is gone")
	// ErrFileTaken says that a row has the file of a send, or that it isn't
	// one the app sends (a thumbnail).
	ErrFileTaken = errors.New("applog: a row has the file")
	// ErrFileVoice says that a send gives a voice file a text or a group.
	ErrFileVoice = errors.New("applog: a voice message has no text and is in no group")
	// ErrGroupSize says that a row names another size than its group's others.
	ErrGroupSize = errors.New("applog: the group has another size")
	// ErrGroupIndex says that a row of the group has this index already.
	ErrGroupIndex = errors.New("applog: the group's index is used")
)

// Log is the log of all operators.
type Log struct {
	db *store.DB
	// accept is a second handle on the same file whose commits are on disk
	// when they return. Only what the app is told to forget goes through it. A
	// transaction on one handle must never wait for one on the other.
	accept *store.DB
	now    func() time.Time

	keep  time.Duration
	most  int
	all   int
	batch int // events pruned in one transaction
	purge int // rows of deleted topics removed in one

	topics, topicsAll int // MaxTopics and MaxTopicsAll

	// afterCursor runs in a snapshot's read, between its cursor and the rest
	// (tests).
	afterCursor func()
	// afterBatch runs after each batch of PurgeOf (tests).
	afterBatch func() error

	mu   sync.Mutex
	wake map[string]chan struct{}
	// inner are the operators whose log gets inner rows.
	inner map[string]bool
}

// Options configures Open.
type Options struct {
	// Now replaces time.Now (tests).
	Now func() time.Time
}

// Open opens the log in db, whose migrations have run. Close it before db.
func Open(ctx context.Context, db *store.DB, o Options) (*Log, error) {
	accept, err := store.Open(ctx, store.Options{Path: db.Path(), Durable: true})
	if err != nil {
		return nil, fmt.Errorf("applog: %w", err)
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	l := &Log{db: db, accept: accept, now: o.Now, keep: eventsFor, most: eventsMax, all: eventsAll, batch: 1000,
		purge: removeBatch, topics: MaxTopics, topicsAll: MaxTopicsAll, wake: map[string]chan struct{}{}, inner: map[string]bool{}}
	if err := l.loadInner(ctx); err != nil {
		_ = accept.Close()
		return nil, fmt.Errorf("applog: %w", err)
	}
	return l, nil
}

// Durable is the log's own handle on the database, for the little else the app
// is told and must not lose. A transaction on it must never wait for one on the
// database the log was opened with, nor the other way round.
func (l *Log) Durable() *store.DB { return l.accept }

// Close closes the log's own handle, not the database it was opened with.
func (l *Log) Close() error { return l.accept.Close() }

// Changed returns a channel that is closed at the operator's next change. Take
// it before reading, so that no change falls in between.
func (l *Log) Changed(operator string) <-chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	ch, ok := l.wake[operator]
	if !ok {
		ch = make(chan struct{})
		l.wake[operator] = ch
	}
	return ch
}

func (l *Log) changed(operator string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if ch, ok := l.wake[operator]; ok {
		close(ch)
		delete(l.wake, operator)
	}
}

// Ahead returns the operators whose newest row is more than a minute ahead of
// the clock, with its time: the clock was wrong once, and new rows get that
// time until the clock has caught up.
func (l *Log) Ahead(ctx context.Context) (map[string]time.Time, error) {
	rows, err := l.db.Read().QueryContext(ctx, `SELECT operator, last_at FROM app_operators WHERE last_at > ?`,
		l.now().Add(time.Minute).UnixMilli())
	if err != nil {
		return nil, fmt.Errorf("applog: %w", err)
	}
	defer rows.Close()
	out := map[string]time.Time{}
	for rows.Next() {
		var operator string
		var at int64
		if err := rows.Scan(&operator, &at); err != nil {
			return nil, fmt.Errorf("applog: %w", err)
		}
		out[operator] = fromMillis(at)
	}
	return out, rows.Err()
}

// Send is a message from the app, checked by the caller.
type Send struct {
	// ClientID is the number the app gave the send, see ParseClientID.
	ClientID int64
	Chat     int64
	// Written is the time the Front gets.
	Written time.Time
	Text    string
	Format  string
	ReplyTo int64 // 0: none
	File    string
	Group   Group // needs a File
	// Intact, when set, says in the transaction that stores the send whether
	// File's bytes are there. It must not use the database. Answer is what of
	// File the answer to the send keeps.
	Intact func(File) error
	Answer func(File) (string, error)
	// Check, when set, says in the transaction that stores the send whether it
	// may be; its error stores nothing. A repeat isn't checked.
	Check func(context.Context, *store.Tx) error
}

// Accepted is the answer to a send, the same for every repeat of it.
type Accepted struct {
	ID       int64
	Chat     int64
	At       time.Time
	ClientID int64
	// File is Send.Answer's, or what retention left of it.
	File string
}

// Accept stores a send and returns its answer. It is on disk by then, so the
// app may forget its copy. A client id that was accepted before stores
// nothing, whatever else the send says, and gives the first answer again.
func (l *Log) Accept(ctx context.Context, operator string, s Send) (a Accepted, repeat bool, err error) {
	err = l.write(ctx, l.accept, "applog.accept", operator, func(t *Tx) error {
		var err error
		if a, repeat, err = sent(ctx, t.tx, operator, s.ClientID); err != nil || repeat {
			return err
		}
		if s.Check != nil {
			if err := s.Check(ctx, t.tx); err != nil {
				return err
			}
		}
		if _, err := loadChat(ctx, t.tx, operator, s.Chat); err != nil {
			return err
		}
		var answer, transcript string
		if s.File != "" {
			var voice bool
			if answer, voice, err = t.sendable(s); err != nil {
				return err
			}
			if voice {
				transcript = TranscriptPending
			}
		}
		row := Row{Chat: s.Chat, From: FromOperator, ClientID: sql.NullInt64{Int64: s.ClientID, Valid: true}, ReplyTo: s.ReplyTo,
			Text: s.Text, Format: s.Format, File: s.File, Group: s.Group, State: StateQueued, Ref: ref(s.ClientID), Written: s.Written,
			Transcript: transcript}
		if s.Group.Key != "" {
			row, err = t.insertGrouped(row)
		} else {
			row, err = t.insertSaid(row)
		}
		if err != nil {
			return err
		}
		a = Accepted{ID: row.ID, Chat: row.Chat, At: row.At, ClientID: s.ClientID, File: answer}
		_, err = t.tx.ExecContext(ctx, `INSERT INTO app_sends (operator, client_id, id, chat, at, file) VALUES (?, ?, ?, ?, ?, ?)`,
			operator, s.ClientID, a.ID, a.Chat, a.At.UnixMilli(), answer)
		return err
	})
	if err != nil {
		return Accepted{}, false, err
	}
	return a, repeat, nil
}

// ParseClientID reads a client id: a signed 64-bit integer in decimal, written
// the one way that has no plus sign and no leading zeros.
func ParseClientID(s string) (int64, bool) {
	n, err := strconv.ParseInt(s, 10, 64)
	return n, err == nil && strconv.FormatInt(n, 10) == s
}

func millis(t time.Time) sql.NullInt64 {
	return sql.NullInt64{Int64: t.UnixMilli(), Valid: !t.IsZero()}
}

func fromMillis(ms int64) time.Time { return time.UnixMilli(ms).UTC() }
