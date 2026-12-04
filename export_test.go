package mxforwarder

import "time"

// ExportedWithClock exposes the internal clock option for tests.
func ExportedWithClock(fn func() time.Time) Option {
	return withClock(fn)
}
