package store

import (
	"path/filepath"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 10, 14, 20, 0, 0, time.UTC)

func openTest(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "data", "repolens.db"), Options{Clock: func() time.Time { return t0 }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}
