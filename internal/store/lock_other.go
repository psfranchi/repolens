//go:build !unix

package store

// Lock is a no-op where flock is unavailable: concurrent monitors are not
// detected there.
type Lock struct{}

// AcquireLock always succeeds on this platform.
func AcquireLock(dbPath string) (*Lock, error) { return &Lock{}, nil }

// Release does nothing.
func (l *Lock) Release() error { return nil }

// Held always reports no holder on this platform.
func Held(dbPath string) (int, bool, error) { return 0, false, nil }
