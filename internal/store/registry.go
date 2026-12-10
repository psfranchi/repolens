package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Repo is a row of the repository registry.
type Repo struct {
	ID         int64
	CommonDir  string // absolute git common dir: the repository's identity
	Name       string
	Toplevel   string // main checkout
	Registered bool   // monitored by a bare `repolens`
	AddedAt    time.Time
	Worktrees  int       // worktrees currently known (not removed)
	LastSeen   time.Time // latest worktree observation; zero if never monitored
}

// UpsertRepo records a repository, registered or not (paths watched with
// `repolens <path>` are recorded but not registered), and returns its ID.
// Registering never unregisters: a watched repository keeps its flag.
func (s *Store) UpsertRepo(ctx context.Context, commonDir, name, toplevel string, register bool) (int64, error) {
	var id int64
	err := s.do(ctx, func(tx *sql.Tx) error {
		now := unixNano(s.clock())
		err := tx.QueryRowContext(ctx, `
			INSERT INTO repos(common_dir, name, toplevel, registered, added_at) VALUES (?, ?, ?, ?, ?)
			ON CONFLICT(common_dir) DO UPDATE SET
				name = excluded.name, toplevel = excluded.toplevel,
				registered = max(registered, excluded.registered),
				removed_at = CASE WHEN excluded.registered = 1 THEN NULL ELSE removed_at END
			RETURNING id`,
			commonDir, name, toplevel, boolInt(register), now).Scan(&id)
		return err
	})
	return id, err
}

// Unregister stops monitoring a repository; its history is kept.
func (s *Store) Unregister(ctx context.Context, id int64) error {
	return s.do(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE repos SET registered = 0, removed_at = ? WHERE id = ?`, unixNano(s.clock()), id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return fmt.Errorf("store: no repo %d", id)
		}
		return nil
	})
}

// Repos lists every recorded repository in registration order.
func (s *Store) Repos(ctx context.Context) ([]Repo, error) {
	rows, err := s.r.QueryContext(ctx, `
		SELECT r.id, r.common_dir, r.name, r.toplevel, r.registered, r.added_at,
			(SELECT count(*) FROM worktrees w WHERE w.repo_id = r.id AND w.removed_at IS NULL),
			(SELECT max(w.last_seen) FROM worktrees w WHERE w.repo_id = r.id)
		FROM repos r ORDER BY r.added_at, r.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Repo
	for rows.Next() {
		var r Repo
		var reg int
		var added int64
		var last sql.NullInt64
		if err := rows.Scan(&r.ID, &r.CommonDir, &r.Name, &r.Toplevel, &reg, &added, &r.Worktrees, &last); err != nil {
			return nil, err
		}
		r.Registered, r.AddedAt = reg == 1, time.Unix(0, added)
		if last.Valid {
			r.LastSeen = time.Unix(0, last.Int64)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Enrollment is the persisted identity of one checkout generation.
type Enrollment struct {
	ID    int64  // worktrees row
	Key   string // model worktree ID
	Gen   int    // 1 for a path's first checkout, +1 each time a removed path reappears
	First bool   // created by this call: nothing is recorded for it yet
}

// EnrollWorktree returns the live generation of the checkout at path in
// repo repoID, creating generation 1, or the next one when the path's last
// generation was retired. baseKey is the model ID of the path; generations
// after the first append "\x00<gen>", as the collector does in a session.
func (s *Store) EnrollWorktree(ctx context.Context, repoID int64, path, baseKey string) (Enrollment, error) {
	var e Enrollment
	err := s.do(ctx, func(tx *sql.Tx) error {
		now := unixNano(s.clock())
		var removed sql.NullInt64
		err := tx.QueryRowContext(ctx, `
			SELECT id, key, gen, removed_at FROM worktrees WHERE repo_id = ? AND path = ?
			ORDER BY gen DESC LIMIT 1`, repoID, path).Scan(&e.ID, &e.Key, &e.Gen, &removed)
		switch {
		case err == nil && !removed.Valid:
			e.First = false
			_, err = tx.ExecContext(ctx, `UPDATE worktrees SET last_seen = ? WHERE id = ?`, now, e.ID)
			return err
		case err == nil:
			e.Gen++
		case errors.Is(err, sql.ErrNoRows):
			e.Gen = 1
		default:
			return err
		}
		e.Key, e.First = genKey(baseKey, e.Gen), true
		return tx.QueryRowContext(ctx, `
			INSERT INTO worktrees(repo_id, path, gen, key, first_seen, last_seen) VALUES (?, ?, ?, ?, ?, ?)
			RETURNING id`, repoID, path, e.Gen, e.Key, now, now).Scan(&e.ID)
	})
	return e, err
}

// RetireWorktree marks a checkout generation removed: the path's next
// enrollment starts a new generation.
func (s *Store) RetireWorktree(ctx context.Context, id int64) error {
	return s.do(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE worktrees SET removed_at = ? WHERE id = ? AND removed_at IS NULL`, unixNano(s.clock()), id)
		return err
	})
}

func genKey(base string, gen int) string {
	if gen == 1 {
		return base
	}
	return fmt.Sprintf("%s\x00%d", base, gen)
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// AgentRoot is a checkout whose agent events RepoLens keeps.
type AgentRoot struct {
	Path      string
	AgentText bool // prompt/response text opted in for its repository
}

// AgentRoots lists the main checkout and the live worktrees of every
// registered repository.
func (s *Store) AgentRoots(ctx context.Context) ([]AgentRoot, error) {
	rows, err := s.r.QueryContext(ctx, `
		SELECT r.toplevel, r.agent_text FROM repos r WHERE r.registered = 1
		UNION
		SELECT w.path, r.agent_text FROM worktrees w JOIN repos r ON r.id = w.repo_id
		WHERE r.registered = 1 AND w.removed_at IS NULL
		ORDER BY 1`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AgentRoot
	for rows.Next() {
		var r AgentRoot
		var text int
		if err := rows.Scan(&r.Path, &text); err != nil {
			return nil, err
		}
		r.AgentText = text == 1
		out = append(out, r)
	}
	return out, rows.Err()
}
