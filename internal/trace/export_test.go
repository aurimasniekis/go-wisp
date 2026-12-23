package trace

import "time"

// SetRetry changes how long s waits before it tries the kept items again. Call
// it before anything is emitted.
func SetRetry(s *DBSink, every time.Duration) { s.retry = every }
