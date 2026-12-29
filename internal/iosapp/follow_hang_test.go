package iosapp_test

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/oggopus"

	"github.com/aurimasniekis/go-wisp/internal/applog"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/iosapp"
	tgram "github.com/aurimasniekis/go-wisp/internal/telegram"
	"github.com/aurimasniekis/go-wisp/internal/trace"
)

// emit stores an item as the assistants do, which tells the follower of it.
func (w *wisp) emit(t *testing.T, it trace.Item) {
	t.Helper()
	if err := trace.EmitAll(w.gw.Items(w.items), []trace.Item{it})(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// TestFollowerBacksOffByOperator: one operator's log that can't be written
// doesn't delay another's rows.
func TestFollowerBacksOffByOperator(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	w := run(t, db, &model{}, options{retry: time.Hour})
	w.opened(t)
	if _, err := w.app.Snapshot(t.Context(), "you", 1); err != nil {
		t.Fatal(err)
	}
	change(t, db, "CREATE TRIGGER refuse BEFORE INSERT ON app_messages WHEN NEW.operator = 'me' BEGIN SELECT RAISE(ABORT, 'no'); END")
	w.emit(t, said(time.Now(), "telegram_chat", "tg-1", "mine"))
	waitFor(t, "a problem", func() bool { return w.gw.FollowProblem() != nil })
	theirs := said(time.Now(), "telegram_chat", "tg-2", "theirs")
	theirs.Trace = "you"
	w.emit(t, theirs)
	waitFor(t, "the other operator's row", func() bool {
		rows, _, err := w.app.History(t.Context(), "you", applog.QuickChat, 0, 10)
		return err == nil && len(rows) == 1
	})
	if err := w.gw.FollowProblem(); err == nil || !strings.Contains(err.Error(), "operator me") {
		t.Errorf("the problem: %v", err)
	}
}

// TestFollowerHangs: while another process holds the database's write lock the
// Health page hears that the rows are behind, Telegram is answered all the same,
// and the rows come once.
func TestFollowerHangs(t *testing.T) {
	t.Parallel()
	db, lock := locked(t, seeded(t))
	w := run(t, db, &model{say: onTelegram}, options{slow: 10 * time.Millisecond})
	w.opened(t)
	w.on(t, "telegram_chat", "tg-0", "hello", "") // the assistant has started
	w.shows(t, "operator telegram done: hello", "assistant telegram to hello: Re: hello")
	unlock := lock()
	defer unlock()
	stored := trace.EmitAll(w.gw.Items(w.items), []trace.Item{said(time.Now(), "telegram_chat", "tg-1", "from before")})
	waitFor(t, "word that the rows are behind", func() bool {
		err := w.gw.FollowProblem()
		return err != nil && strings.Contains(err.Error(), "behind")
	})
	answered := make(chan error, 1)
	go func() {
		_, err := w.lm.Message(t.Context(), "me", front.Msg{ID: "tg-2", Source: "telegram_chat", Text: "while locked", At: time.Now()})
		answered <- err
	}()
	waitFor(t, "the answer on Telegram", func() bool { return len(w.tg.sent()) == 2 })
	unlock()
	if err := errors.Join(stored(t.Context()), <-answered); err != nil {
		t.Fatal(err)
	}
	w.shows(t, "operator telegram done: hello", "assistant telegram to hello: Re: hello", "operator telegram done: from before",
		"operator telegram done: while locked", "assistant telegram to while locked: Re: while locked")
	waitFor(t, "an end of the problem", func() bool { return w.gw.FollowProblem() == nil })
}

// TestVoiceNoteOnAHangingDisk: keeping a voice note holds its message up only so
// long.
func TestVoiceNoteOnAHangingDisk(t *testing.T) {
	t.Parallel()
	entered, hung := make(chan struct{}, 1), make(chan struct{})
	w := run(t, seeded(t), &model{}, options{free: func(string) (uint64, error) {
		entered <- struct{}{}
		<-hung
		return 0, errors.New("the disk is back")
	}})
	t.Cleanup(func() { close(hung) })
	w.opened(t)
	iosapp.SetKeepVoiceLimit(w.gw, 2*time.Second)
	within(t, 30*time.Second, "the message going on", func() {
		if f := w.voiceNote(t, "tg-1"); f != nil {
			t.Errorf("kept %+v", f)
		}
	})
	select {
	case <-entered:
	default:
		t.Error("the disk was not asked")
	}
}

// TestVoiceNoteKeptAsTheTimeEnds: a note that is kept when its caller looks is
// kept, also when the time for it has ended meanwhile.
func TestVoiceNoteKeptAsTheTimeEnds(t *testing.T) {
	t.Parallel()
	w := run(t, seeded(t), &model{}, options{})
	w.opened(t)
	ogg, err := oggopus.Encode(tone(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	// Select picks at random between two ready cases: many tries.
	for i := range 30 {
		ctx, cancel := context.WithCancel(t.Context())
		iosapp.HookKeepWait(w.gw, func(ready func() bool) {
			for !ready() {
				time.Sleep(time.Millisecond)
			}
			cancel()
		})
		f := w.gw.KeepVoice(ctx, "me", tgram.VoiceNote{OGG: ogg, Seconds: 1, Message: fmt.Sprint("tg-", i),
			Waveform: base64.StdEncoding.EncodeToString(make([]byte, 63))})
		if f == nil {
			t.Fatalf("try %d: a kept note was reported as not kept", i)
		}
	}
}

// TestClockSetBack: once the clock is set back while wisp runs, what is said
// still gets rows, though it is dated before what was read.
func TestClockSetBack(t *testing.T) {
	t.Parallel()
	db := seeded(t)
	w := run(t, db, &model{}, options{})
	w.opened(t)
	insert(t, db, said(time.Now().Add(3*time.Hour), "telegram_chat", "tg-1", "before"))
	w.shows(t, "operator telegram done: before")
	insert(t, db, said(time.Now(), "telegram_chat", "tg-2", "after"))
	w.shows(t, "operator telegram done: before", "operator telegram done: after")
}
