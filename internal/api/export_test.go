package api

import "time"

// SetAppStreamTimes shortens the event stream's times for a test.
func SetAppStreamTimes(d *Deps, check, ping, reread time.Duration) {
	d.appStreams.check, d.appStreams.ping, d.appStreams.reread = check, ping, reread
}

// SetAppStreamHooks runs checking at the start of each check of an open
// stream, and afterRead after each of its reads of the log.
func SetAppStreamHooks(d *Deps, checking, afterRead func()) {
	d.appStreams.checking, d.appStreams.afterRead = checking, afterRead
}
