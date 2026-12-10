//go:build unix

package agent

import (
	"fmt"
	"os"
	"syscall"
)

// openLockedAppend opens (creating, 0600, never through a symlink) the
// spool file for appending and takes its exclusive lock. If a drain
// renamed the file while this waited for the lock, it retries on the new
// file, so no append lands in a file already drained.
func openLockedAppend(path string) (*os.File, error) {
	for range 10 {
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
		if err != nil {
			return nil, err
		}
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
			f.Close()
			return nil, err
		}
		held, err1 := f.Stat()
		named, err2 := os.Lstat(path)
		if err1 == nil && err2 == nil && os.SameFile(held, named) {
			return f, nil
		}
		closeLocked(f)
	}
	return nil, fmt.Errorf("spool %s keeps moving", path)
}

// openLocked opens an existing spool file for reading under its
// exclusive lock.
func openLocked(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func closeLocked(f *os.File) {
	syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	f.Close()
}
