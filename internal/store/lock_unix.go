//go:build unix

package store

import (
	"errors"
	"os"
	"strconv"
	"strings"
	"syscall"
)

// Lock is a held monitor lock.
type Lock struct{ f *os.File }

// AcquireLock takes the monitor lock of the database at dbPath without
// waiting. When another process holds it the error is a *LockedError.
func AcquireLock(dbPath string) (*Lock, error) {
	f, err := os.OpenFile(LockPath(dbPath), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		defer f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, &LockedError{PID: readPID(f)}
		}
		return nil, err
	}
	if err := f.Truncate(0); err == nil {
		f.WriteAt([]byte(strconv.Itoa(os.Getpid())+"\n"), 0)
	}
	return &Lock{f: f}, nil
}

// Release drops the lock.
func (l *Lock) Release() error {
	if l == nil || l.f == nil {
		return nil
	}
	syscall.Flock(int(l.f.Fd()), syscall.LOCK_UN)
	err := l.f.Close()
	l.f = nil
	return err
}

// Held reports whether a monitor holds the lock of the database at dbPath,
// with its pid.
func Held(dbPath string) (int, bool, error) {
	if _, err := os.Stat(LockPath(dbPath)); errors.Is(err, os.ErrNotExist) {
		return 0, false, nil
	}
	l, err := AcquireLock(dbPath)
	var le *LockedError
	switch {
	case errors.As(err, &le):
		return le.PID, true, nil
	case err != nil:
		return 0, false, err
	}
	return 0, false, l.Release()
}

func readPID(f *os.File) int {
	b := make([]byte, 32)
	n, _ := f.ReadAt(b, 0)
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b[:n])))
	return pid
}
