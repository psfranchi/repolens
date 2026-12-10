//go:build unix

package store

import (
	"os"
	"path/filepath"
	"testing"
)

// The database and lock files are never opened through a symlink (another
// user's file, or one outside the data dir), and a data dir others can
// write to is refused.
func TestOpenRefusesSymlinksAndSharedDirs(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(dir, "repolens.db")
	if err := os.Symlink(victim, db); err != nil {
		t.Fatal(err)
	}
	if s, err := Open(db, Options{}); err == nil {
		s.Close()
		t.Error("opened a database through a symlink")
	}
	if err := os.Symlink(victim, LockPath(filepath.Join(dir, "other.db"))); err != nil {
		t.Fatal(err)
	}
	if l, err := AcquireLock(filepath.Join(dir, "other.db")); err == nil {
		l.Release()
		t.Error("took a lock through a symlink")
	}
	if b, _ := os.ReadFile(victim); string(b) != "keep" {
		t.Errorf("symlink target changed: %q", b)
	}

	shared := filepath.Join(t.TempDir(), "shared")
	if err := os.Mkdir(shared, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(shared, 0o777); err != nil {
		t.Fatal(err)
	}
	if s, err := Open(filepath.Join(shared, "repolens.db"), Options{}); err == nil {
		s.Close()
		t.Error("opened a database in a world-writable directory")
	}
	if l, err := AcquireLock(filepath.Join(shared, "repolens.db")); err == nil {
		l.Release()
		t.Error("took a lock in a world-writable directory")
	}
}
