package api

import (
	"context"
	"io/fs"
	"time"
)

// SetAppStreamTimes shortens the event stream's times for a test.
func SetAppStreamTimes(d *Deps, check, ping, reread time.Duration) {
	d.appStreams.check, d.appStreams.ping, d.appStreams.reread = check, ping, reread
}

// SetAppStreamRepeat shortens how often an open progress is sent again.
func SetAppStreamRepeat(d *Deps, repeat time.Duration) { d.appStreams.repeat = repeat }

// AppStreams is how many places the operator's streams hold.
func AppStreams(d *Deps, operator string) int {
	d.appStreams.mu.Lock()
	defer d.appStreams.mu.Unlock()
	return len(d.appStreams.open[operator])
}

// SetAccessHook runs f before the caller's access is read, after the request
// was authenticated.
func SetAccessHook(d *Deps, f func()) { d.accessing = f }

// SetRevokeHook shows f the context an unlink ends the sessions with.
func SetRevokeHook(d *Deps, f func(context.Context)) { d.revoking = f }

// SetAppStreamRechecked runs f in each check of an open stream, after the
// credential held and before the account is read.
func SetAppStreamRechecked(d *Deps, f func()) { d.appStreams.rechecked = f }

// SetAppStreamHooks runs checking at the start of each check of an open
// stream, and afterRead after each of its reads of the log.
func SetAppStreamHooks(d *Deps, checking, afterRead func()) {
	d.appStreams.checking, d.appStreams.afterRead = checking, afterRead
}

// SetAppStreamRefused runs f in a check of an open stream that refuses, before
// it looks at the credential again.
func SetAppStreamRefused(d *Deps, f func()) { d.appStreams.refused = f }

// SetAppTerminalBegun runs f in a terminal stream after its start was sent.
func SetAppTerminalBegun(d *Deps, f func()) { d.appTerminals.afterRead = f }

// AppTerminals is how many places the operator's terminal streams hold.
func AppTerminals(d *Deps, operator string) int {
	d.appTerminals.mu.Lock()
	defer d.appTerminals.mu.Unlock()
	return len(d.appTerminals.open[operator])
}

// HoldRecordingReads takes all turns to read recordings, and has who waits for
// one give up after wait. release gives them back.
func HoldRecordingReads(d *Deps, wait time.Duration) (release func()) {
	d.appReads.wait = wait
	turns := d.appReads.turns()
	for range cap(turns) {
		turns <- struct{}{}
	}
	return func() {
		for range cap(turns) {
			<-turns
		}
	}
}

// ReadsUntil is a recording as a terminal stream reads it.
func ReadsUntil(ctx context.Context, fsys fs.FS) fs.FS { return readsUntil{ctx, fsys} }
