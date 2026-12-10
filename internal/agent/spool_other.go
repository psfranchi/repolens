//go:build !unix

package agent

import "os"

// Without flock, appends rely on O_APPEND writes of one record batch;
// a drain may race a concurrent append on these platforms.
func openLockedAppend(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
}

func openLocked(path string) (*os.File, error) { return os.Open(path) }

func closeLocked(f *os.File) { f.Close() }
