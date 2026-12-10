//go:build unix

package store

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// checkDir refuses a data directory another user owns or can write to
// (world, or a group other than the user's own): they could swap the
// database or lock file for a link.
func checkDir(dir string) error {
	fi, err := os.Stat(dir)
	if err != nil {
		return err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if ok && int(st.Uid) != os.Geteuid() {
		return fmt.Errorf("store: %s belongs to another user", dir)
	}
	// Group-writable is fine for the user's own (usually private) group,
	// as umask 002 systems create directories.
	groupOK := ok && int(st.Gid) == os.Getegid()
	if perm := fi.Mode().Perm(); perm&0o002 != 0 || (perm&0o020 != 0 && !groupOK) {
		return fmt.Errorf("store: %s is writable by other users (chmod 700 it)", dir)
	}
	return nil
}

// openPrivate opens (creating) a file of the data directory without
// following a symlink, checks it is a regular file of ours, and makes it
// 0600 through the descriptor.
func openPrivate(path string, flag int) (*os.File, error) {
	if err := checkDir(filepath.Dir(path)); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, flag|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, fmt.Errorf("store: open %s: %w (a symlink?)", path, err)
	}
	fi, err := f.Stat()
	if err == nil && !fi.Mode().IsRegular() {
		err = fmt.Errorf("store: %s is not a regular file", path)
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); err == nil && ok && int(st.Uid) != os.Geteuid() {
		err = fmt.Errorf("store: %s belongs to another user", path)
	}
	if err == nil {
		err = f.Chmod(0o600)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}
