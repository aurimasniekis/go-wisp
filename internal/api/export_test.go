package api

import "time"

// SetAppStreamTimes shortens the event stream's times for a test.
func SetAppStreamTimes(d *Deps, check, ping, reread time.Duration) {
	d.appStreams.check, d.appStreams.ping, d.appStreams.reread = check, ping, reread
}
