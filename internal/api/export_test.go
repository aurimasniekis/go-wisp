package api

import "time"

// SetAppStreamTimes shortens the event stream's times for a test.
func SetAppStreamTimes(d *Deps, check, ping, reread time.Duration) {
	d.appStreams.check, d.appStreams.ping, d.appStreams.reread = check, ping, reread
}

// AppStreams is how many places the operator's streams hold.
func AppStreams(d *Deps, operator string) int {
	d.appStreams.mu.Lock()
	defer d.appStreams.mu.Unlock()
	return len(d.appStreams.open[operator])
}

// SetAppStreamHooks runs checking at the start of each check of an open
// stream, and afterRead after each of its reads of the log.
func SetAppStreamHooks(d *Deps, checking, afterRead func()) {
	d.appStreams.checking, d.appStreams.afterRead = checking, afterRead
}
