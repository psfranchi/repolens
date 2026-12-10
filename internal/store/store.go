// Package store persists RepoLens history in a local SQLite database:
// registered repositories, worktree generations, file versions, observations,
// commits, review pointers and content snapshots.
//
// All writes go through one writer goroutine (Store.do), each in its own
// transaction; reads use a separate query-only connection pool.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"time"

	_ "modernc.org/sqlite" // registers the "sqlite" driver
)

// Options configure a Store.
type Options struct {
	// Clock returns the current time; nil means time.Now. Tests inject a
	// fake clock so stored timestamps are deterministic.
	Clock func() time.Time
	// Locked: the caller holds the monitor lock (AcquireLock). Otherwise a
	// database that needs migrating is migrated only if the lock is free,
	// taken for the migration.
	Locked bool
}

// ErrClosed is returned by writes after Close.
var ErrClosed = errors.New("store: closed")

// Store is an open history database.
type Store struct {
	path  string
	clock func() time.Time
	w     *sql.DB // single writer connection
	r     *sql.DB // query-only reader pool

	mu     sync.RWMutex // guards closed and sends on jobs
	closed bool
	jobs   chan job
	done   chan struct{} // closed when the writer goroutine has drained jobs
}

type job struct {
	ctx  context.Context
	fn   func(*sql.Tx) error
	errc chan error
}

// pragmas apply to every connection.
var pragmas = []string{
	"busy_timeout(5000)",
	"foreign_keys(ON)",
	"journal_mode(WAL)",
	"synchronous(NORMAL)",
	"secure_delete(ON)",
}

// Open opens (creating if needed) the database at path and migrates it to
// the latest schema. The directory is created 0700 and the file 0600.
func Open(path string, opt Options) (*Store, error) {
	if opt.Clock == nil {
		opt.Clock = time.Now
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if err := prepareFile(abs); err != nil {
		return nil, err
	}
	w, err := sql.Open("sqlite", dsn(abs, "_txlock=immediate"))
	if err != nil {
		return nil, err
	}
	w.SetMaxOpenConns(1)
	if err := w.Ping(); err != nil {
		w.Close()
		return nil, fmt.Errorf("open %s: %w", abs, err)
	}
	if err := migrateLocked(w, abs, opt.Locked); err != nil {
		w.Close()
		return nil, err
	}
	r, err := sql.Open("sqlite", dsn(abs, "_pragma=query_only(ON)"))
	if err != nil {
		w.Close()
		return nil, err
	}
	s := &Store{path: abs, clock: opt.Clock, w: w, r: r, jobs: make(chan job, 64), done: make(chan struct{})}
	go s.writer()
	return s, nil
}

// ErrReadOnly is returned by writes to a store opened with OpenReadOnly.
var ErrReadOnly = errors.New("store: opened read-only")

// OpenReadOnly opens an existing database for reading only: no monitor
// lock, no migration (a database on another schema version is refused),
// every write fails with ErrReadOnly. It suits status commands that must
// not disturb a running monitor.
func OpenReadOnly(path string) (*Store, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(abs); err != nil {
		return nil, err
	}
	// mode=ro and reader pragmas only: opening never changes the database
	// (no journal_mode switch, no lock taken to make one).
	r, err := sql.Open("sqlite", "file:"+(&url.URL{Path: abs}).EscapedPath()+
		"?mode=ro&_pragma="+url.QueryEscape("busy_timeout(5000)")+"&_pragma="+url.QueryEscape("query_only(ON)"))
	if err != nil {
		return nil, err
	}
	ms, err := loadMigrations(migrations)
	if err == nil {
		var cur int
		if cur, err = userVersion(context.Background(), r); err == nil && cur != len(ms) {
			err = fmt.Errorf("store: %s is at schema version %d, this RepoLens uses %d", abs, cur, len(ms))
		}
	}
	if err != nil {
		r.Close()
		return nil, err
	}
	s := &Store{path: abs, clock: time.Now, r: r, jobs: make(chan job), done: make(chan struct{})}
	go s.writer()
	return s, nil
}

// migrateLocked migrates the database under the monitor lock, never under
// a running monitor that has the old schema open.
func migrateLocked(w *sql.DB, abs string, locked bool) error {
	ctx := context.Background()
	if !locked {
		ms, err := loadMigrations(migrations)
		if err != nil {
			return err
		}
		cur, err := userVersion(ctx, w)
		if err != nil {
			return err
		}
		if cur < len(ms) {
			l, err := AcquireLock(abs)
			var le *LockedError
			if errors.As(err, &le) {
				return fmt.Errorf("database needs upgrading but a monitor is running (pid %d); quit it first", le.PID)
			}
			if err != nil {
				return err
			}
			defer l.Release()
		}
	}
	return migrate(ctx, w, abs, migrations)
}

// prepareFile creates the database directory (0700) and file (0600) so
// SQLite never creates them with looser permissions; its -wal and -shm files
// copy the database file's mode.
func prepareFile(path string) error {
	dir := filepath.Dir(path)
	if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	f, err := openPrivate(path, os.O_RDWR)
	if err != nil {
		return err
	}
	return f.Close()
}

func dsn(path string, extra ...string) string {
	q := ""
	for _, p := range pragmas {
		q += "&_pragma=" + url.QueryEscape(p)
	}
	for _, e := range extra {
		q += "&" + e
	}
	return "file:" + (&url.URL{Path: path}).EscapedPath() + "?" + q[1:]
}

// Path is the absolute database file path.
func (s *Store) Path() string { return s.path }

// Now is the store's clock.
func (s *Store) Now() time.Time { return s.clock() }

// do runs fn in a write transaction on the writer goroutine and returns its
// error. fn's changes commit only when it returns nil.
func (s *Store) do(ctx context.Context, fn func(*sql.Tx) error) error {
	j := job{ctx: ctx, fn: fn, errc: make(chan error, 1)}
	s.mu.RLock()
	if s.closed {
		s.mu.RUnlock()
		return ErrClosed
	}
	select {
	case s.jobs <- j:
	case <-ctx.Done():
		s.mu.RUnlock()
		return ctx.Err()
	}
	s.mu.RUnlock()
	return <-j.errc
}

func (s *Store) writer() {
	defer close(s.done)
	for j := range s.jobs {
		j.errc <- s.run(j)
	}
}

func (s *Store) run(j job) (err error) {
	if err := j.ctx.Err(); err != nil {
		return err
	}
	if s.w == nil {
		return ErrReadOnly
	}
	tx, err := s.w.BeginTx(j.ctx, nil)
	if err != nil {
		return err
	}
	defer func() {
		if p := recover(); p != nil {
			tx.Rollback()
			err = fmt.Errorf("store: write panicked: %v", p)
		}
	}()
	if err := j.fn(tx); err != nil {
		tx.Rollback()
		return err
	}
	return tx.Commit()
}

// Close waits for queued writes to finish, then closes the database.
func (s *Store) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	close(s.jobs)
	s.mu.Unlock()
	<-s.done
	if s.w == nil {
		return s.r.Close()
	}
	return errors.Join(s.r.Close(), s.w.Close())
}

// Size is the bytes the database occupies on disk, its WAL included.
func (s *Store) Size() int64 {
	var n int64
	for _, suffix := range []string{"", "-wal"} {
		if fi, err := os.Stat(s.path + suffix); err == nil {
			n += fi.Size()
		}
	}
	return n
}

func unixNano(t time.Time) int64 { return t.UTC().UnixNano() }
