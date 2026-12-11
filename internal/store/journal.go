package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/psfranchi/repolens/internal/gitsrc"
	"github.com/psfranchi/repolens/internal/model"
)

// Version states as stored. StateCommitted and StateResolved end a path's
// pending review (retention.go).
var stateNames = map[model.CommitState]string{
	model.Uncommitted:     "uncommitted",
	model.Staged:          "staged",
	model.PartiallyStaged: "partially_staged",
	model.Committed:       StateCommitted,
	model.Untracked:       "untracked",
	model.Resolved:        StateResolved,
}

func stateOf(name string) model.CommitState {
	for s, n := range stateNames {
		if n == name {
			return s
		}
	}
	return model.Uncommitted
}

// JournalOptions configure a Journal.
type JournalOptions struct {
	PID     int
	Version string
	// BudgetBytes is the snapshot budget enforced after each write that
	// stored content; 0 disables it.
	BudgetBytes int64
	// Notify reports a problem the user should see (e.g. a latest version
	// losing its snapshot to the budget). nil drops them.
	Notify func(string)
}

// Journal records one monitor run's observations: it implements
// gitsrc.Journal on a Store. Create it with StartJournal, Close it on a
// clean exit.
type Journal struct {
	s     *Store
	opt   JournalOptions
	runID int64

	mu  sync.Mutex
	wts map[string]wtRef // by worktree key
}

type wtRef struct{ id, repoID int64 }

var _ gitsrc.Journal = (*Journal)(nil)

// StartJournal records the start of a monitor run.
func (s *Store) StartJournal(ctx context.Context, opt JournalOptions) (*Journal, error) {
	j := &Journal{s: s, opt: opt, wts: map[string]wtRef{}}
	err := s.do(ctx, func(tx *sql.Tx) error {
		now := unixNano(s.clock())
		return tx.QueryRowContext(ctx, `INSERT INTO runs(pid, version, started_at, heartbeat_at) VALUES (?, ?, ?, ?) RETURNING id`,
			opt.PID, opt.Version, now, now).Scan(&j.runID)
	})
	return j, err
}

// Close records a clean end of the run: monitored stretches end now.
func (j *Journal) Close(ctx context.Context) error {
	return j.s.do(ctx, func(tx *sql.Tx) error {
		now := unixNano(j.s.clock())
		if _, err := tx.ExecContext(ctx, `UPDATE coverage SET last_seen = ? WHERE run_id = ?`, now, j.runID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE runs SET ended_at = ?, heartbeat_at = ?, clean_exit = 1 WHERE id = ?`, now, now, j.runID)
		return err
	})
}

// Enroll returns the checkout's generation and its recorded tracker state,
// and starts its coverage for this run.
func (j *Journal) Enroll(ctx context.Context, repo gitsrc.Repo, w model.Worktree) (gitsrc.Resume, error) {
	repoID, err := j.repoID(ctx, repo)
	if err != nil {
		return gitsrc.Resume{}, err
	}
	e, err := j.s.EnrollWorktree(ctx, repoID, w.Path, w.ID)
	if err != nil {
		return gitsrc.Resume{}, err
	}
	j.mu.Lock()
	j.wts[e.Key] = wtRef{e.ID, repoID}
	j.mu.Unlock()
	r := gitsrc.Resume{ID: e.Key}
	err = j.s.do(ctx, func(tx *sql.Tx) error {
		now := unixNano(j.s.clock())
		var last sql.NullInt64
		// The most recent run's end, not the latest timestamp ever seen: a
		// run under a clock that was ahead must not hide the next gap.
		err := tx.QueryRowContext(ctx, `SELECT last_seen FROM coverage WHERE worktree_id = ? AND run_id <> ?
			ORDER BY run_id DESC LIMIT 1`, e.ID, j.runID).Scan(&last)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO coverage(worktree_id, run_id, start, last_seen) VALUES (?, ?, ?, ?)
			ON CONFLICT(worktree_id, run_id) DO UPDATE SET last_seen = excluded.last_seen`, e.ID, j.runID, now, now); err != nil {
			return err
		}
		if last.Valid {
			r.LastSeen = time.Unix(0, last.Int64)
		}
		if err := markNew(ctx, tx, e, repoID, j.runID, w.New); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `SELECT new_checkout = 1 FROM worktrees WHERE id = ?`, e.ID).Scan(&r.New); err != nil {
			return err
		}
		return loadResume(ctx, tx, e.ID, e.Key, &r)
	})
	return r, err
}

// markNew records a checkout generation first enrolled while its repository
// was already monitored: in this run after it started (seen, the
// collector's flag) or in an earlier run (another checkout's coverage).
func markNew(ctx context.Context, tx *sql.Tx, e Enrollment, repoID, runID int64, seen bool) error {
	if !e.First {
		return nil
	}
	_, err := tx.ExecContext(ctx, `UPDATE worktrees SET new_checkout = 1 WHERE id = ? AND (? OR EXISTS (
		SELECT 1 FROM coverage c JOIN worktrees o ON o.id = c.worktree_id WHERE o.repo_id = ? AND c.run_id < ?))`,
		e.ID, seen, repoID, runID)
	return err
}

// repoID finds (or records, unregistered) the repository.
func (j *Journal) repoID(ctx context.Context, repo gitsrc.Repo) (int64, error) {
	var id int64
	err := j.s.r.QueryRowContext(ctx, `SELECT id FROM repos WHERE common_dir = ?`, repo.CommonDir).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return j.s.UpsertRepo(ctx, repo.CommonDir, repo.Name, repo.Dir, false)
	}
	return id, err
}

// loadResume fills r with the worktree's recorded tracker state; r.First
// when there is none.
func loadResume(ctx context.Context, tx *sql.Tx, wid int64, key string, r *gitsrc.Resume) error {
	var h gitsrc.HeadState
	var detached, unborn int
	err := tx.QueryRowContext(ctx, `SELECT head_oid, branch, detached, unborn FROM tracker_state WHERE worktree_id = ?`, wid).
		Scan(&h.OID, &h.Branch, &detached, &unborn)
	if errors.Is(err, sql.ErrNoRows) {
		r.First = true
		return nil
	}
	if err != nil {
		return err
	}
	h.Detached, h.Unborn = detached == 1, unborn == 1
	r.Head = h
	r.Seq, r.Latest = map[string]int{}, map[string]model.FileVersion{}
	rows, err := tx.QueryContext(ctx, `SELECT path, seq FROM path_seq WHERE worktree_id = ?`, wid)
	if err != nil {
		return err
	}
	for rows.Next() {
		var p string
		var n int
		if err := rows.Scan(&p, &n); err != nil {
			rows.Close()
			return err
		}
		r.Seq[p] = n
	}
	rows.Close()
	rows, err = tx.QueryContext(ctx, `
		SELECT t.path, t.x, t.y, t.orig_path, t.untracked, t.conflict, t.index_oid, t.stat, t.content_hash, t.seq,
			coalesce(f.key, ''), coalesce(f.head_oid, ''), coalesce(f.at_startup, 0)
		FROM tracker_paths t LEFT JOIN file_versions f ON f.id = t.latest_version_id
		WHERE t.worktree_id = ? ORDER BY t.path`, wid)
	if err != nil {
		return err
	}
	var latest []string
	for rows.Next() {
		var p gitsrc.PathState
		var x, y string
		var untracked, conflict, atStartup int
		var work sql.NullString
		if err := rows.Scan(&p.Path, &x, &y, &p.OrigPath, &untracked, &conflict, &p.IndexOID, &p.Stat, &work, &p.Seq,
			&p.Latest, &p.HeadOID, &atStartup); err != nil {
			rows.Close()
			return err
		}
		p.X, p.Y, p.Work, p.Conflict = letter(x), letter(y), work.String, conflict == 1
		p.Untracked = untracked == 1 && p.X == '?'
		p.AlsoUntracked = untracked == 1 && p.X != '?'
		r.Paths = append(r.Paths, p)
		if p.Latest != "" {
			latest = append(latest, p.Latest)
			if atStartup == 1 {
				r.DirtyAtStart = append(r.DirtyAtStart, p.Path)
			}
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, k := range latest {
		v, ok, err := storedVersion(ctx, tx, k)
		if err != nil {
			return err
		}
		if ok {
			r.Latest[v.Path] = v.Model()
		}
	}
	var keys []string
	krows, err := tx.QueryContext(ctx, `SELECT key FROM observations WHERE worktree_id = ?`, wid)
	if err != nil {
		return err
	}
	defer krows.Close()
	for krows.Next() {
		var k string
		if err := krows.Scan(&k); err != nil {
			return err
		}
		keys = append(keys, k)
	}
	for _, k := range keys {
		if n, err := strconv.Atoi(strings.TrimPrefix(k, key+"#")); err == nil && n > r.Acts {
			r.Acts = n
		}
	}
	return krows.Err()
}

func letter(s string) byte {
	if s == "" {
		return '.'
	}
	return s[0]
}

// querier is a transaction or the reader pool.
type querier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

const versionColumns = `f.key, w.key, f.path, f.orig_path, f.seq, f.observed_at, f.state, f.commit_oid, f.x, f.y,
	f.head_oid, f.index_oid, coalesce(f.work_hash, ''), coalesce(f.index_hash, ''), f.snapshot, f.size, f.from_label, f.to_label`

// storedVersion reads one version by key.
func storedVersion(ctx context.Context, q querier, key string) (gitsrc.StoredVersion, bool, error) {
	v, err := scanVersion(q.QueryRowContext(ctx, `SELECT `+versionColumns+`
		FROM file_versions f JOIN worktrees w ON w.id = f.worktree_id WHERE f.key = ?`, key))
	if errors.Is(err, sql.ErrNoRows) {
		return v, false, nil
	}
	return v, err == nil, err
}

type scanner interface{ Scan(dest ...any) error }

func scanVersion(row scanner) (gitsrc.StoredVersion, error) {
	var v gitsrc.StoredVersion
	var observed int64
	var state, commit, x, y string
	err := row.Scan(&v.ID, &v.Worktree, &v.Path, &v.OrigPath, &v.Seq, &observed, &state, &commit, &x, &y,
		&v.HeadOID, &v.IndexOID, &v.WorkHash, &v.IndexHash, &v.Snapshot, &v.Size, &v.From, &v.To)
	if err != nil {
		return v, err
	}
	v.ObservedAt, v.State, v.X, v.Y = time.Unix(0, observed), stateOf(state), letter(x), letter(y)
	v.Untracked = v.Y == '?'
	if len(commit) > 7 {
		commit = commit[:7]
	}
	v.CommitSHA = commit
	if v.Snapshot == gitsrc.SnapNone {
		v.Snapshot = ""
	}
	return v, nil
}

// ref returns the worktree row and repository of a worktree key.
func (j *Journal) ref(ctx context.Context, tx *sql.Tx, key string) (wtRef, error) {
	j.mu.Lock()
	r, ok := j.wts[key]
	j.mu.Unlock()
	if ok {
		return r, nil
	}
	err := tx.QueryRowContext(ctx, `SELECT id, repo_id FROM worktrees WHERE key = ?`, key).Scan(&r.id, &r.repoID)
	if errors.Is(err, sql.ErrNoRows) {
		return r, fmt.Errorf("store: worktree %q not enrolled", key)
	}
	return r, err
}

// Record writes one poll's observations in one transaction, then enforces
// the snapshot budget when content was stored.
func (j *Journal) Record(ctx context.Context, b gitsrc.Batch) error {
	stored := false
	err := j.s.do(ctx, func(tx *sql.Tx) error {
		stored = false
		ref, err := j.ref(ctx, tx, b.Worktree)
		if err != nil {
			return err
		}
		at := unixNano(b.At)
		if h := b.Head; h != nil {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO tracker_state(worktree_id, head_oid, branch, detached, unborn, updated_at) VALUES (?, ?, ?, ?, ?, ?)
				ON CONFLICT(worktree_id) DO UPDATE SET head_oid = excluded.head_oid, branch = excluded.branch,
					detached = excluded.detached, unborn = excluded.unborn, updated_at = excluded.updated_at`,
				ref.id, h.OID, h.Branch, boolInt(h.Detached), boolInt(h.Unborn), at); err != nil {
				return err
			}
		}
		for _, v := range b.Versions {
			s, err := j.recordVersion(ctx, tx, ref, v)
			if err != nil {
				return err
			}
			stored = stored || s
		}
		commitOf := map[string]string{}
		for _, c := range b.Commits {
			commitOf[c.Activity] = c.OID
		}
		for _, o := range b.Observations {
			if err := j.recordObservation(ctx, tx, ref, o, at, commitOf[o.Activity.ID]); err != nil {
				return err
			}
		}
		for _, c := range b.Commits {
			if err := recordCommit(ctx, tx, ref, c); err != nil {
				return err
			}
		}
		for _, p := range b.Paths {
			if err := recordPath(ctx, tx, ref.id, p); err != nil {
				return err
			}
		}
		for _, p := range b.Gone {
			if _, err := tx.ExecContext(ctx, `DELETE FROM tracker_paths WHERE worktree_id = ? AND path = ?`, ref.id, p); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, `UPDATE coverage SET last_seen = max(last_seen, ?) WHERE worktree_id = ? AND run_id = ?`,
			at, ref.id, j.runID)
		return err
	})
	if err != nil || !stored || j.opt.BudgetBytes <= 0 {
		return err
	}
	res, err := j.s.EnforceBudget(ctx, j.opt.BudgetBytes)
	if err != nil {
		return fmt.Errorf("%w: snapshot budget: %w", gitsrc.ErrRecorded, err)
	}
	if res.LatestEvicted && j.opt.Notify != nil {
		j.opt.Notify("snapshot budget reached: some latest versions lost their stored content (raise snapshots.budget_bytes)")
	}
	return nil
}

// recordVersion inserts a new version with its content, or updates the
// state of a recorded one. It reports whether content was stored.
func (j *Journal) recordVersion(ctx context.Context, tx *sql.Tx, ref wtRef, r gitsrc.VersionRecord) (bool, error) {
	v := r.Version
	if !r.New {
		_, err := tx.ExecContext(ctx, `UPDATE file_versions SET state = ?, commit_oid = ? WHERE key = ?`,
			stateNames[v.State], v.CommitSHA, v.ID)
		return false, err
	}
	stored := false
	var work, index sql.NullString
	if r.Work != nil {
		h, err := j.s.putBlob(ctx, tx, r.Work)
		if err != nil {
			return false, err
		}
		work, stored = sql.NullString{String: h, Valid: true}, true
	}
	switch {
	case r.Index != nil:
		h, err := j.s.putBlob(ctx, tx, r.Index)
		if err != nil {
			return false, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO git_blobs(repo_id, oid, hash) VALUES (?, ?, ?)
			ON CONFLICT(repo_id, oid) DO UPDATE SET hash = excluded.hash`, ref.repoID, r.IndexOID, h); err != nil {
			return false, err
		}
		index, stored = sql.NullString{String: h, Valid: true}, true
	case r.IndexOID != "" && r.Snapshot != gitsrc.SnapExcluded:
		// Never for an excluded path: the cache may hold the same bytes
		// staged earlier at an allowed path.
		err := tx.QueryRowContext(ctx, `SELECT hash FROM git_blobs WHERE repo_id = ? AND oid = ?`, ref.repoID, r.IndexOID).Scan(&index)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return false, err
		}
	}
	y := string(r.Y)
	if r.Untracked {
		y = "?" // an untracked file sits at the path (see StoredVersion.Model)
	}
	snap := r.Snapshot
	if snap == "" {
		snap = gitsrc.SnapNone
	}
	_, err := tx.ExecContext(ctx, `
		INSERT INTO file_versions(key, worktree_id, path, orig_path, seq, prior_id, observed_at, state, commit_oid, x, y,
			at_startup, resumed, from_label, to_label, head_oid, index_oid, work_hash, index_hash, snapshot, size)
		VALUES (?, ?, ?, ?, ?, (SELECT id FROM file_versions WHERE worktree_id = ? AND path = ? AND seq = ?), ?, ?, ?, ?, ?,
			?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT DO NOTHING`,
		v.ID, ref.id, v.Path, v.OrigPath, v.Seq, ref.id, v.Path, v.Seq-1, unixNano(v.ObservedAt), stateNames[v.State],
		v.CommitSHA, string(r.X), y, boolInt(r.AtStartup), boolInt(r.Resumed), v.From, v.To, r.HeadOID, r.IndexOID,
		work, index, snap, r.Size)
	if err != nil {
		return false, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO path_seq(worktree_id, path, seq) VALUES (?, ?, ?)
		ON CONFLICT(worktree_id, path) DO UPDATE SET seq = max(seq, excluded.seq)`, ref.id, v.Path, v.Seq)
	return stored, err
}

func (j *Journal) recordObservation(ctx context.Context, tx *sql.Tx, ref wtRef, o gitsrc.Observation, at int64, commitOID string) error {
	a := o.Activity
	if commitOID == "" {
		commitOID = a.CommitSHA
	}
	var oid sql.NullInt64
	err := tx.QueryRowContext(ctx, `
		INSERT INTO observations(key, worktree_id, kind, source, observed_at, start, "end", summary, head_kind, commit_oid, run_id)
		VALUES (?, ?, ?, 'git', ?, ?, ?, ?, nullif(?, ''), nullif(?, ''), ?)
		ON CONFLICT(key) DO NOTHING RETURNING id`,
		a.ID, ref.id, o.Kind, at, unixNano(a.Start), unixNano(a.End), a.Summary, a.HeadKind, commitOID, j.runID).Scan(&oid)
	if errors.Is(err, sql.ErrNoRows) {
		return nil // recorded already
	}
	if err != nil {
		return err
	}
	for _, vid := range a.VersionIDs {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO observation_versions(observation_id, version_id)
			SELECT ?, id FROM file_versions WHERE key = ?`, oid.Int64, vid); err != nil {
			return err
		}
	}
	return nil
}

func recordCommit(ctx context.Context, tx *sql.Tx, ref wtRef, c gitsrc.CommitRecord) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO commits(repo_id, oid, subject, author, author_time, parents) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT DO NOTHING`, ref.repoID, c.OID, c.Subject, c.Author, unixNano(c.Time), strings.Join(c.Parents, " ")); err != nil {
		return err
	}
	for _, f := range c.Files {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO commit_files(repo_id, oid, path) VALUES (?, ?, ?)`, ref.repoID, c.OID, f); err != nil {
			return err
		}
	}
	_, err := tx.ExecContext(ctx, `
		INSERT INTO worktree_commits(worktree_id, oid, observation_id, backfilled, seen, rewritten)
		VALUES (?, ?, (SELECT id FROM observations WHERE key = ?), ?, ?, ?)
		ON CONFLICT(worktree_id, oid) DO UPDATE SET
			observation_id = coalesce(excluded.observation_id, observation_id),
			rewritten = max(rewritten, excluded.rewritten)`,
		ref.id, c.OID, c.Activity, boolInt(c.Backfilled), boolInt(c.Seen), boolInt(c.Rewritten))
	return err
}

func recordPath(ctx context.Context, tx *sql.Tx, wid int64, p gitsrc.PathState) error {
	var work sql.NullString
	if p.Work != "" {
		work = sql.NullString{String: p.Work, Valid: true}
	}
	_, err := tx.ExecContext(ctx, `
		INSERT INTO tracker_paths(worktree_id, path, x, y, orig_path, untracked, conflict, index_oid, stat, content_hash, seq, latest_version_id)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, (SELECT id FROM file_versions WHERE key = ?))
		ON CONFLICT(worktree_id, path) DO UPDATE SET x = excluded.x, y = excluded.y, orig_path = excluded.orig_path,
			untracked = excluded.untracked, conflict = excluded.conflict, index_oid = excluded.index_oid,
			stat = excluded.stat, content_hash = excluded.content_hash, seq = excluded.seq,
			latest_version_id = coalesce(excluded.latest_version_id, latest_version_id)`,
		wid, p.Path, string(p.X), string(p.Y), p.OrigPath, boolInt(p.Untracked || p.AlsoUntracked), boolInt(p.Conflict),
		p.IndexOID, p.Stat, work, p.Seq, p.Latest)
	return err
}

// Heartbeat extends the worktree's monitored stretch to now.
func (j *Journal) Heartbeat(ctx context.Context, worktree string) error {
	return j.s.do(ctx, func(tx *sql.Tx) error {
		ref, err := j.ref(ctx, tx, worktree)
		if err != nil {
			return err
		}
		now := unixNano(j.s.clock())
		if _, err := tx.ExecContext(ctx, `UPDATE coverage SET last_seen = max(last_seen, ?) WHERE worktree_id = ? AND run_id = ?`,
			now, ref.id, j.runID); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE runs SET heartbeat_at = max(heartbeat_at, ?) WHERE id = ?`, now, j.runID)
		return err
	})
}

// Retire marks the worktree's checkout removed.
func (j *Journal) Retire(ctx context.Context, worktree string) error {
	var id int64
	err := j.s.r.QueryRowContext(ctx, `SELECT id FROM worktrees WHERE key = ?`, worktree).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	j.mu.Lock()
	delete(j.wts, worktree)
	j.mu.Unlock()
	return j.s.RetireWorktree(ctx, id)
}

// KnownGitBlobs returns which git blob OIDs have stored content in the
// worktree's repository.
func (j *Journal) KnownGitBlobs(ctx context.Context, worktree string, oids []string) (map[string]bool, error) {
	known := map[string]bool{}
	for _, o := range oids {
		var n int
		err := j.s.r.QueryRowContext(ctx, `SELECT count(*) FROM git_blobs g JOIN worktrees w ON w.repo_id = g.repo_id
			WHERE w.key = ? AND g.oid = ?`, worktree, o).Scan(&n)
		if err != nil {
			return nil, err
		}
		known[o] = n > 0
	}
	return known, nil
}

// Snapshot returns what is stored of a version.
func (j *Journal) Snapshot(ctx context.Context, versionID string) (gitsrc.StoredVersion, bool, error) {
	return storedVersion(ctx, j.s.r, versionID)
}

// Blob returns stored content by hash.
func (j *Journal) Blob(ctx context.Context, hash string) ([]byte, error) { return j.s.Blob(ctx, hash) }
