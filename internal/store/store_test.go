package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestOpenPermissions(t *testing.T) {
	s := openTest(t)
	for path, want := range map[string]os.FileMode{filepath.Dir(s.Path()): 0o700, s.Path(): 0o600} {
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := fi.Mode().Perm(); got != want {
			t.Errorf("%s mode = %o, want %o", path, got, want)
		}
	}
	if _, err := s.PutBlob(context.Background(), []byte("x")); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(s.Path() + "-wal"); err == nil && fi.Mode().Perm() != 0o600 {
		t.Errorf("wal mode = %o, want 600", fi.Mode().Perm())
	}
}

func TestPragmas(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	want := map[string]string{"journal_mode": "wal", "foreign_keys": "1", "synchronous": "1", "busy_timeout": "5000", "secure_delete": "1"}
	for p, v := range want {
		var got string
		if err := s.r.QueryRowContext(ctx, "PRAGMA "+p).Scan(&got); err != nil {
			t.Fatal(p, err)
		}
		if got != v {
			t.Errorf("reader %s = %s, want %s", p, got, v)
		}
	}
	if _, err := s.r.ExecContext(ctx, `INSERT INTO meta(k, v) VALUES ('x', 1)`); err == nil {
		t.Error("reader pool accepted a write; want query_only")
	}
}

func TestConcurrentWrites(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	var wg sync.WaitGroup
	for i := range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := s.do(ctx, func(tx *sql.Tx) error {
				_, err := tx.Exec(`INSERT INTO meta(k, v) VALUES (?, ?)`, "k"+string(rune('A'+i)), i)
				return err
			})
			if err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	var n int
	s.r.QueryRow(`SELECT count(*) FROM meta`).Scan(&n)
	if n != 50 {
		t.Errorf("rows = %d, want 50", n)
	}
}

func TestDoRollsBackOnError(t *testing.T) {
	s := openTest(t)
	boom := errors.New("boom")
	err := s.do(context.Background(), func(tx *sql.Tx) error {
		if _, err := s.putBlob(context.Background(), tx, []byte("orphan?")); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	var n int
	s.r.QueryRow(`SELECT count(*) FROM blobs`).Scan(&n)
	if n != 0 {
		t.Errorf("blobs = %d after a failed write, want 0", n)
	}
	if b, _ := s.BlobBytes(context.Background()); b != 0 {
		t.Errorf("blob_bytes = %d, want 0", b)
	}
}

func TestCloseDrainsQueuedWrites(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	var wg sync.WaitGroup
	started := make(chan struct{}, 20)
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			started <- struct{}{}
			err := s.do(ctx, func(tx *sql.Tx) error {
				_, err := tx.Exec(`INSERT INTO meta(k, v) VALUES (?, ?)`, "c"+string(rune('A'+i)), i)
				return err
			})
			if err != nil && !errors.Is(err, ErrClosed) {
				t.Error(err)
			}
		}()
	}
	for range 20 {
		<-started
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	if err := s.do(ctx, func(*sql.Tx) error { return nil }); !errors.Is(err, ErrClosed) {
		t.Errorf("do after Close = %v, want ErrClosed", err)
	}
	if err := s.Close(); err != nil {
		t.Errorf("second Close = %v", err)
	}
}

func TestLock(t *testing.T) {
	db := filepath.Join(t.TempDir(), "repolens.db")
	if _, held, err := Held(db); err != nil || held {
		t.Fatalf("Held before any lock = %v, %v", held, err)
	}
	l, err := AcquireLock(db)
	if err != nil {
		t.Fatal(err)
	}
	_, err = AcquireLock(db)
	var le *LockedError
	if !errors.As(err, &le) || le.PID != os.Getpid() {
		t.Fatalf("second lock = %v, want LockedError with our pid", err)
	}
	if want := "already running (pid "; len(err.Error()) < len(want) || err.Error()[:len(want)] != want || !strings.Contains(err.Error(), "a different --db") {
		t.Errorf("message = %q", err)
	}
	if pid, held, err := Held(db); err != nil || !held || pid != os.Getpid() {
		t.Errorf("Held = %d, %v, %v", pid, held, err)
	}
	if fi, _ := os.Stat(LockPath(db)); fi.Mode().Perm() != 0o600 {
		t.Errorf("lock mode = %o", fi.Mode().Perm())
	}
	l.Release()
	if _, held, _ := Held(db); held {
		t.Error("held after Release")
	}
	l2, err := AcquireLock(db)
	if err != nil {
		t.Fatal(err)
	}
	l2.Release()
}

func TestOpenReadOnly(t *testing.T) {
	ctx := context.Background()
	if _, err := OpenReadOnly(filepath.Join(t.TempDir(), "missing.db")); err == nil {
		t.Fatal("missing database opened")
	}
	s := openTest(t)
	if err := s.RecordIngestProblem(ctx, "spool", 3, ""); err != nil {
		t.Fatal(err)
	}
	ro, err := OpenReadOnly(s.Path()) // the writer is still open: no lock needed
	if err != nil {
		t.Fatal(err)
	}
	h, err := ro.AdapterHealth(ctx)
	if err != nil || len(h) != 1 || h[0].Drops != 3 {
		t.Fatalf("health %+v, %v", h, err)
	}
	if err := ro.RecordIngestProblem(ctx, "spool", 4, ""); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("write on a read-only store: %v", err)
	}
	if err := ro.Close(); err != nil {
		t.Fatal(err)
	}
}

// OpenReadOnly never changes the database: a rollback-journal database
// keeps its journal mode (S10), and a closed WAL one still opens.
func TestOpenReadOnlyKeepsJournalMode(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "repolens.db")
	s, err := Open(path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RecordIngestProblem(ctx, "spool", 3, ""); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	mode := func(set string) string {
		t.Helper()
		db, err := sql.Open("sqlite", "file:"+path)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		var m string
		q := "PRAGMA journal_mode"
		if set != "" {
			q += " = " + set
		}
		if err := db.QueryRow(q).Scan(&m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	ro, err := OpenReadOnly(path) // WAL, no monitor running
	if err != nil {
		t.Fatal(err)
	}
	if h, err := ro.AdapterHealth(ctx); err != nil || len(h) != 1 {
		t.Fatalf("health %+v, %v", h, err)
	}
	ro.Close()
	if m := mode("DELETE"); m != "delete" {
		t.Fatalf("journal mode %q", m)
	}
	ro, err = OpenReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	if h, err := ro.AdapterHealth(ctx); err != nil || len(h) != 1 {
		t.Fatalf("health %+v, %v", h, err)
	}
	ro.Close()
	if m := mode(""); m != "delete" {
		t.Fatalf("status changed the journal mode to %q", m)
	}
}
