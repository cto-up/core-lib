//go:build testutils

package mailer

// ForgetDeliveryLog undoes SetDeliveryLog: the log is process-wide, and a later
// test must not find a closed database behind it.
func ForgetDeliveryLog() { installed.Store(nil) }
