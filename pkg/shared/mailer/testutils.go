//go:build testutils

package mailer

import "time"

// ForgetDeliveryLog undoes SetDeliveryLog: the log is process-wide, and a later
// test must not find a closed database behind it.
func ForgetDeliveryLog() { installed.Store(nil) }

// SetClock gives the delivery log another clock.
func SetClock(now func() time.Time) {
	l := *installed.Load()
	l.now = now
	installed.Store(&l)
}
