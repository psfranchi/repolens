//go:build unix

package gitsrc

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestContentIDNeverBlocks: a path swapped for a FIFO (or a symlink to one)
// after it was listed must not block hashing, nor be hashed.
func TestContentIDNeverBlocks(t *testing.T) {
	dir := t.TempDir()
	fifo := filepath.Join(dir, "fifo")
	if err := syscall.Mkfifo(fifo, 0o644); err != nil {
		t.Skip("mkfifo:", err)
	}
	for name, swap := range map[string]func(p string) error{
		"to-fifo":    func(p string) error { return syscall.Mkfifo(p, 0o644) },
		"to-symlink": func(p string) error { return os.Symlink(fifo, p) },
	} {
		p := filepath.Join(dir, name)
		write(t, dir, name, "content\n")
		fi, err := os.Lstat(p)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
		if err := swap(p); err != nil {
			t.Fatal(err)
		}
		done := make(chan string, 1)
		go func() { done <- contentID(dir, name, fi) }()
		select {
		case id := <-done:
			if strings.HasPrefix(id, "sha256:") {
				t.Errorf("%s: hashed a swapped path: %s", name, id)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("%s: contentID blocked", name)
		}
	}
}
