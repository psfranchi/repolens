package store

import (
	"context"
	"database/sql"
	"time"
)

// Stored file_versions.state values that end a path's pending review: the
// change was committed, or left git status without a commit. Every other
// state (uncommitted, staged, untracked, ...) is pending.
const (
	StateCommitted = "committed"
	StateResolved  = "resolved"
)

// GapKeep is how long offline/suspend gap observations survive retention
// whatever retention_days says.
const GapKeep = 30 * 24 * time.Hour

// latestCTE names each path's latest version (highest seq) with its state;
// SQLite returns the bare state column from the row holding max(seq).
const latestCTE = `latest(worktree_id, path, seq, state) AS (
	SELECT worktree_id, path, max(seq), state FROM file_versions GROUP BY worktree_id, path)`

// RetentionResult counts what Retention deleted.
type RetentionResult struct {
	Observations int64
	Versions     int64
	Blobs        int64
	BlobBytes    int64 // stored bytes freed
	Agent        AgentPurge
}

// Retention deletes history older than retentionDays before now: file
// versions of settled paths (latest version committed or resolved) and
// reviewed superseded versions, observations no longer linked to a version,
// then blobs nothing references. It never deletes by age the latest
// version of a pending path, unreviewed pending versions, versions a review
// pointer names, gap observations younger than GapKeep, commit
// observations, commits or review pointers. Agent events older than the
// cutoff go too, with the turns (and their stored text) and sessions they
// leave empty. retentionDays 0 disables it.
func (s *Store) Retention(ctx context.Context, now time.Time, retentionDays int) (RetentionResult, error) {
	var res RetentionResult
	if retentionDays <= 0 {
		return res, nil
	}
	cutoff := unixNano(now.Add(-time.Duration(retentionDays) * 24 * time.Hour))
	gapCutoff := unixNano(now.Add(-GapKeep))
	err := s.do(ctx, func(tx *sql.Tx) error {
		res = RetentionResult{}
		ids, err := int64s(ctx, tx, `WITH `+latestCTE+`
			SELECT f.id FROM file_versions f
			JOIN latest l ON l.worktree_id = f.worktree_id AND l.path = f.path
			LEFT JOIN review_pointers rp ON rp.worktree_id = f.worktree_id AND rp.path = f.path
			LEFT JOIN file_versions pv ON pv.id = rp.version_id
			WHERE f.observed_at < ?
				AND f.id NOT IN (SELECT version_id FROM review_pointers)
				AND f.id NOT IN (SELECT latest_version_id FROM tracker_paths WHERE latest_version_id IS NOT NULL)
				AND (l.state IN (?, ?) OR (f.seq < l.seq AND f.seq <= coalesce(pv.seq, 0)))`,
			cutoff, StateCommitted, StateResolved)
		if err != nil {
			return err
		}
		for _, id := range ids {
			if _, err := tx.ExecContext(ctx, `DELETE FROM file_versions WHERE id = ?`, id); err != nil {
				return err
			}
		}
		res.Versions = int64(len(ids))
		r, err := tx.ExecContext(ctx, `
			DELETE FROM observations
			WHERE "end" < ?
				AND NOT EXISTS (SELECT 1 FROM observation_versions ov WHERE ov.observation_id = observations.id)
				AND id NOT IN (SELECT observation_id FROM worktree_commits WHERE observation_id IS NOT NULL)
				AND NOT (kind = 'gap' AND "end" >= ?)`, cutoff, gapCutoff)
		if err != nil {
			return err
		}
		res.Observations, _ = r.RowsAffected()
		if res.Agent, err = purgeAgentsBefore(ctx, tx, 0, cutoff); err != nil {
			return err
		}
		res.Blobs, res.BlobBytes, err = sweepBlobs(ctx, tx)
		return err
	})
	if err == nil && res.Blobs > 0 {
		s.flushWAL(ctx)
	}
	return res, err
}

// BudgetResult reports what EnforceBudget evicted.
type BudgetResult struct {
	Evicted       int64 // versions whose snapshot was evicted
	Blobs         int64 // blobs deleted
	BlobBytes     int64 // stored bytes freed
	LatestEvicted bool  // a path's latest version lost its snapshot: tell the user
	OverBudget    bool  // still over budget after evicting everything evictable
}

// EnforceBudget evicts snapshots until the stored blob bytes fit in
// budgetBytes, oldest first within each tier: superseded versions of
// settled paths (or themselves settled), then reviewed superseded versions,
// then any superseded version, and only as a last resort latest versions
// (settled paths first). An evicted version keeps its row with
// snapshot 'evicted' and no hashes; blobs it alone referenced are deleted.
// budgetBytes 0 disables it.
func (s *Store) EnforceBudget(ctx context.Context, budgetBytes int64) (BudgetResult, error) {
	var res BudgetResult
	if budgetBytes <= 0 {
		return res, nil
	}
	err := s.do(ctx, func(tx *sql.Tx) error {
		res = BudgetResult{}
		used, err := blobBytes(ctx, tx)
		if err != nil || used <= budgetBytes {
			return err
		}
		type cand struct {
			id                  int64
			latest              bool
			workHash, indexHash sql.NullString
		}
		rows, err := tx.QueryContext(ctx, `WITH `+latestCTE+`
			SELECT f.id, f.seq = l.seq, f.work_hash, f.index_hash FROM file_versions f
			JOIN latest l ON l.worktree_id = f.worktree_id AND l.path = f.path
			LEFT JOIN review_pointers rp ON rp.worktree_id = f.worktree_id AND rp.path = f.path
			LEFT JOIN file_versions pv ON pv.id = rp.version_id
			WHERE f.work_hash IS NOT NULL OR f.index_hash IS NOT NULL
			ORDER BY CASE
				WHEN f.seq < l.seq AND (l.state IN (?1, ?2) OR f.state IN (?1, ?2)) THEN 0
				WHEN f.seq < l.seq AND f.seq <= coalesce(pv.seq, 0) THEN 1
				WHEN f.seq < l.seq THEN 2
				WHEN l.state IN (?1, ?2) THEN 3
				ELSE 4 END,
				f.observed_at, f.id`, StateCommitted, StateResolved)
		if err != nil {
			return err
		}
		var cands []cand
		for rows.Next() {
			var c cand
			if err := rows.Scan(&c.id, &c.latest, &c.workHash, &c.indexHash); err != nil {
				rows.Close()
				return err
			}
			cands = append(cands, c)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, c := range cands {
			if used <= budgetBytes {
				break
			}
			if _, err := tx.ExecContext(ctx, `
				UPDATE file_versions SET work_hash = NULL, index_hash = NULL,
					snapshot = CASE WHEN snapshot = 'stored' THEN 'evicted' ELSE snapshot END
				WHERE id = ?`, c.id); err != nil {
				return err
			}
			res.Evicted++
			res.LatestEvicted = res.LatestEvicted || c.latest
			for _, h := range []sql.NullString{c.workHash, c.indexHash} {
				if !h.Valid {
					continue
				}
				freed, err := dropBlobIfUnused(ctx, tx, h.String)
				if err != nil {
					return err
				}
				if freed >= 0 {
					res.Blobs++
					res.BlobBytes += freed
					used -= freed
				}
			}
		}
		res.OverBudget = used > budgetBytes
		return setBlobBytes(ctx, tx)
	})
	if err == nil && res.Blobs > 0 {
		s.flushWAL(ctx)
	}
	return res, err
}

// flushWAL checkpoints the WAL into the database and truncates it, so
// deleted snapshot bytes (zeroed in the database by secure_delete) do not
// linger in old WAL frames for the rest of the session. Best effort: a
// reader holding an old snapshot makes it a partial checkpoint, retried
// after the next deletion.
func (s *Store) flushWAL(ctx context.Context) {
	s.mu.RLock()
	closed := s.closed
	s.mu.RUnlock()
	if !closed {
		_ = s.checkpoint(ctx)
	}
}

// dropBlobIfUnused deletes the blob hash (and its git_blobs cache rows)
// when no file version references it, returning its stored size, or -1
// when it is still referenced or already gone.
func dropBlobIfUnused(ctx context.Context, tx *sql.Tx, hash string) (int64, error) {
	var used bool
	if err := tx.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM file_versions WHERE work_hash = ?1 OR index_hash = ?1)`, hash).Scan(&used); err != nil || used {
		return -1, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM git_blobs WHERE hash = ?`, hash); err != nil {
		return -1, err
	}
	var size int64
	err := tx.QueryRowContext(ctx, `DELETE FROM blobs WHERE hash = ? RETURNING stored_size`, hash).Scan(&size)
	if err == sql.ErrNoRows {
		return -1, nil
	}
	return size, err
}

// sweepBlobs deletes every blob no file version references (dropping the
// git_blobs cache rows that pointed at them) and recomputes
// meta.blob_bytes. It returns the blobs deleted and their stored bytes.
func sweepBlobs(ctx context.Context, tx *sql.Tx) (int64, int64, error) {
	const unused = `hash NOT IN (SELECT work_hash FROM file_versions WHERE work_hash IS NOT NULL
		UNION SELECT index_hash FROM file_versions WHERE index_hash IS NOT NULL)`
	if _, err := tx.ExecContext(ctx, `DELETE FROM git_blobs WHERE `+unused); err != nil {
		return 0, 0, err
	}
	var n, bytes int64
	if err := tx.QueryRowContext(ctx, `SELECT count(*), coalesce(sum(stored_size), 0) FROM blobs WHERE `+unused).Scan(&n, &bytes); err != nil {
		return 0, 0, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM blobs WHERE `+unused); err != nil {
		return 0, 0, err
	}
	return n, bytes, setBlobBytes(ctx, tx)
}

// setBlobBytes recomputes meta.blob_bytes from the blobs table.
func setBlobBytes(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO meta(k, v) VALUES (?, (SELECT coalesce(sum(stored_size), 0) FROM blobs))
		ON CONFLICT(k) DO UPDATE SET v = excluded.v`, blobBytesKey)
	return err
}

func blobBytes(ctx context.Context, tx *sql.Tx) (int64, error) {
	var n sql.NullInt64
	err := tx.QueryRowContext(ctx, `SELECT v FROM meta WHERE k = ?`, blobBytesKey).Scan(&n)
	if err == sql.ErrNoRows {
		return 0, nil
	}
	return n.Int64, err
}

func int64s(ctx context.Context, tx *sql.Tx, query string, args ...any) ([]int64, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}
