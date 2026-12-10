package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"time"
)

// PurgeScope selects the history Purge deletes.
type PurgeScope struct {
	// RepoID limits the purge to one repository; 0 means every repository.
	RepoID int64
	// Before, when set, limits the purge to history older than it
	// (versions observed and observations ended before it), whatever its
	// review state. Zero means all of the scope's history.
	Before time.Time
	// SnapshotsOnly evicts content snapshots instead of deleting rows.
	SnapshotsOnly bool
	// Registry also deletes the repos rows in scope. Only with a zero
	// Before and without SnapshotsOnly.
	Registry bool
}

// PurgeSummary counts what a purge deletes (or, for a dry run, would).
type PurgeSummary struct {
	Repos        int64
	Worktrees    int64
	Observations int64
	Versions     int64
	Commits      int64
	Sessions     int64 // agent sessions (their turns, text and events go with them)
	Turns        int64
	AgentEvents  int64
	Evicted      int64 // versions whose snapshot was evicted (SnapshotsOnly)
	Blobs        int64
	BlobBytes    int64 // stored snapshot bytes freed
	Backups      int64 // migration backups (<db>.bak-v*), full copies deleted too
}

// Empty reports whether the purge touches nothing.
func (p PurgeSummary) Empty() bool { return p == PurgeSummary{} }

var errDryRun = errors.New("store: dry run")

// Purge deletes the history in scope and every blob left unreferenced.
// With apply false nothing changes: the work runs in a transaction that is
// rolled back, so the summary is exactly what applying would do. After
// applying, call Compact so deleted bytes leave the files. Callers must hold
// the monitor lock.
func (s *Store) Purge(ctx context.Context, scope PurgeScope, apply bool) (PurgeSummary, error) {
	if scope.Registry && (!scope.Before.IsZero() || scope.SnapshotsOnly) {
		return PurgeSummary{}, errors.New("store: purging the registry needs the whole history in scope")
	}
	var sum PurgeSummary
	err := s.do(ctx, func(tx *sql.Tx) error {
		sum = PurgeSummary{}
		var err error
		switch {
		case scope.SnapshotsOnly:
			err = purgeSnapshots(ctx, tx, scope, &sum)
		case scope.Before.IsZero():
			err = purgeAll(ctx, tx, scope, &sum)
		default:
			err = purgeBefore(ctx, tx, scope, &sum)
		}
		if err != nil {
			return err
		}
		if sum.Blobs, sum.BlobBytes, err = sweepBlobs(ctx, tx); err != nil {
			return err
		}
		if !apply {
			return errDryRun
		}
		return nil
	})
	if errors.Is(err, errDryRun) {
		err = nil
	}
	if err != nil {
		return sum, err
	}
	baks, err := backupFiles(s.path)
	if err != nil {
		return sum, err
	}
	sum.Backups = int64(len(baks))
	if apply {
		for _, b := range baks {
			if err := os.Remove(b); err != nil && !errors.Is(err, os.ErrNotExist) {
				return sum, err
			}
		}
	}
	return sum, nil
}

// inScope is a worktree_id filter for scope.RepoID (bound twice).
const inScope = `(?1 = 0 OR worktree_id IN (SELECT id FROM worktrees WHERE repo_id = ?1))`

func purgeSnapshots(ctx context.Context, tx *sql.Tx, scope PurgeScope, sum *PurgeSummary) error {
	before := int64(1<<63 - 1)
	if !scope.Before.IsZero() {
		before = unixNano(scope.Before)
	}
	r, err := tx.ExecContext(ctx, `
		UPDATE file_versions SET work_hash = NULL, index_hash = NULL,
			snapshot = CASE WHEN snapshot = 'stored' THEN 'evicted' ELSE snapshot END
		WHERE (work_hash IS NOT NULL OR index_hash IS NOT NULL) AND observed_at < ?2 AND `+inScope,
		scope.RepoID, before)
	if err != nil {
		return err
	}
	sum.Evicted, err = r.RowsAffected()
	return err
}

func purgeBefore(ctx context.Context, tx *sql.Tx, scope PurgeScope, sum *PurgeSummary) error {
	before := unixNano(scope.Before)
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM review_pointers WHERE version_id IN
			(SELECT id FROM file_versions WHERE observed_at < ?2 AND `+inScope+`)`,
		scope.RepoID, before); err != nil {
		return err
	}
	var err error
	if sum.Versions, err = exec(ctx, tx, `DELETE FROM file_versions WHERE observed_at < ?2 AND `+inScope, scope.RepoID, before); err != nil {
		return err
	}
	if sum.Observations, err = exec(ctx, tx, `DELETE FROM observations WHERE "end" < ?2 AND `+inScope, scope.RepoID, before); err != nil {
		return err
	}
	ap, err := purgeAgentsBefore(ctx, tx, scope.RepoID, before)
	sum.Sessions, sum.Turns, sum.AgentEvents = ap.Sessions, ap.Turns, ap.Events
	return err
}

func purgeAll(ctx context.Context, tx *sql.Tx, scope PurgeScope, sum *PurgeSummary) error {
	counts := []struct {
		n     *int64
		query string
	}{
		{&sum.Worktrees, `SELECT count(*) FROM worktrees WHERE (?1 = 0 OR repo_id = ?1)`},
		{&sum.Observations, `SELECT count(*) FROM observations WHERE ` + inScope},
		{&sum.Versions, `SELECT count(*) FROM file_versions WHERE ` + inScope},
		{&sum.Commits, `SELECT count(*) FROM commits WHERE (?1 = 0 OR repo_id = ?1)`},
	}
	for _, c := range counts {
		if err := tx.QueryRowContext(ctx, c.query, scope.RepoID).Scan(c.n); err != nil {
			return err
		}
	}
	ap, err := purgeAgentsAll(ctx, tx, scope.RepoID)
	if err != nil {
		return err
	}
	sum.Sessions, sum.Turns, sum.AgentEvents = ap.Sessions, ap.Turns, ap.Events
	stmts := []string{
		// review pointers name versions without a cascade: drop them first
		`DELETE FROM review_pointers WHERE ` + inScope,
		`DELETE FROM worktrees WHERE (?1 = 0 OR repo_id = ?1)`, // cascades to all per-worktree tables
		`DELETE FROM commits WHERE (?1 = 0 OR repo_id = ?1)`,
		`DELETE FROM git_blobs WHERE (?1 = 0 OR repo_id = ?1)`,
	}
	if scope.RepoID == 0 {
		stmts = append(stmts, `DELETE FROM runs`)
	}
	for _, q := range stmts {
		if _, err := tx.ExecContext(ctx, q, scope.RepoID); err != nil {
			return err
		}
	}
	if !scope.Registry {
		return nil
	}
	sum.Repos, err = exec(ctx, tx, `DELETE FROM repos WHERE (?1 = 0 OR id = ?1)`, scope.RepoID)
	return err
}

func exec(ctx context.Context, tx *sql.Tx, query string, args ...any) (int64, error) {
	r, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	return r.RowsAffected()
}

// Compact makes deleted bytes leave the database files: it checkpoints the
// WAL into the database and truncates it, rebuilds the database with VACUUM
// (secure_delete has already zeroed freed pages), and truncates the WAL
// again. It waits for queued writes.
func (s *Store) Compact(ctx context.Context) error {
	s.mu.RLock()
	closed := s.closed
	s.mu.RUnlock()
	if closed {
		return ErrClosed
	}
	// s.w has a single connection, so these run between writer transactions.
	if err := s.checkpoint(ctx); err != nil {
		return err
	}
	if _, err := s.w.ExecContext(ctx, `VACUUM`); err != nil {
		return err
	}
	return s.checkpoint(ctx)
}

func (s *Store) checkpoint(ctx context.Context) error {
	var busy, logFrames, done int
	if err := s.w.QueryRowContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &logFrames, &done); err != nil {
		return err
	}
	if busy != 0 {
		return errors.New("store: WAL checkpoint blocked by a reader; run purge again")
	}
	return nil
}
