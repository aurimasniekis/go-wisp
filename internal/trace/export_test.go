package trace

import "time"

// SetAfter replaces the timer of the wait for the kept items. Call it before
// anything is emitted.
func SetAfter(s *DBSink, after func(time.Duration) <-chan time.Time) { s.after = after }

// SetRetry changes how long s waits before it tries the kept items again. Call
// it before anything is emitted.
func SetRetry(s *DBSink, every time.Duration) { s.retry = every }
