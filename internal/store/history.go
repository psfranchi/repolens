package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/psfranchi/repolens/internal/gitsrc"
	"github.com/psfranchi/repolens/internal/model"
)

// SetReviewed moves the review pointer of the version's path forward to
// it; a pointer on a newer version stays.
func (s *Store) SetReviewed(ctx context.Context, versionID string) error {
	return s.do(ctx, func(tx *sql.Tx) error {
		var id, wid, seq int64
		var path string
		err := tx.QueryRowContext(ctx, `SELECT id, worktree_id, path, seq FROM file_versions WHERE key = ?`, versionID).
			Scan(&id, &wid, &path, &seq)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("store: no version %q", versionID)
		}
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `
			INSERT INTO review_pointers(worktree_id, path, version_id, reviewed_at) VALUES (?, ?, ?, ?)
			ON CONFLICT(worktree_id, path) DO UPDATE SET version_id = excluded.version_id, reviewed_at = excluded.reviewed_at
			WHERE (SELECT seq FROM file_versions WHERE id = review_pointers.version_id) IS NULL
				OR (SELECT seq FROM file_versions WHERE id = review_pointers.version_id) <= ?`,
			wid, path, id, unixNano(s.clock()), seq)
		return err
	})
}

// MarkCommitSeen records that the commit (short or full SHA) was opened in
// the worktree.
func (s *Store) MarkCommitSeen(ctx context.Context, worktree, sha string) error {
	if sha == "" {
		return nil
	}
	return s.do(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE worktree_commits SET seen = 1
			WHERE worktree_id = (SELECT id FROM worktrees WHERE key = ?) AND substr(oid, 1, length(?)) = ?`, worktree, sha, sha)
		return err
	})
}

// LoadOptions bound what LoadState restores.
type LoadOptions struct {
	Window        time.Duration // activities that ended this long ago or less
	MaxActivities int           // newest activities per worktree
	CommonDirs    []string      // only these repositories (all when empty)
}

// Review is a restored review pointer.
type Review struct{ Worktree, Path, Version string }

// Loaded is history restored at startup: one update per live worktree,
// in registration order, whose events are all Restored, and the review
// pointers.
type Loaded struct {
	Updates []model.Update
	Reviews []Review
}

type loadWT struct {
	id                    int64
	key, path, project    string
	toplevel              string
	head, branch          string
	detached, unborn      bool
	hasState              bool
	isNew                 bool
	repoID                int64
	activities, unseenSHA []string
}

// LoadState restores the recent history of the live worktrees: their
// activities within the window, the enrollment backfill whatever its
// age, the versions those name, the latest
// version of each dirty path, the commits and unseen commits, and the
// review pointers.
func (s *Store) LoadState(ctx context.Context, opt LoadOptions) (Loaded, error) {
	var out Loaded
	wts, err := s.loadWorktrees(ctx, opt.CommonDirs)
	if err != nil {
		return out, err
	}
	cutoff := unixNano(s.clock().Add(-opt.Window))
	for _, w := range wts {
		u, reviews, err := s.loadWorktree(ctx, w, cutoff, opt.MaxActivities)
		if err != nil {
			return out, fmt.Errorf("load %s: %w", w.path, err)
		}
		out.Updates = append(out.Updates, u)
		out.Reviews = append(out.Reviews, reviews...)
	}
	return out, nil
}

func (s *Store) loadWorktrees(ctx context.Context, commonDirs []string) ([]loadWT, error) {
	rows, err := s.r.QueryContext(ctx, `
		SELECT w.id, w.key, w.path, r.name, r.toplevel, r.common_dir, r.id,
			coalesce(t.head_oid, ''), coalesce(t.branch, ''), coalesce(t.detached, 0), coalesce(t.unborn, 0), t.worktree_id IS NOT NULL,
			w.new_checkout = 1
		FROM worktrees w JOIN repos r ON r.id = w.repo_id LEFT JOIN tracker_state t ON t.worktree_id = w.id
		WHERE w.removed_at IS NULL ORDER BY r.added_at, r.id, w.first_seen, w.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []loadWT
	for rows.Next() {
		var w loadWT
		var common string
		var detached, unborn int
		if err := rows.Scan(&w.id, &w.key, &w.path, &w.project, &w.toplevel, &common, &w.repoID,
			&w.head, &w.branch, &detached, &unborn, &w.hasState, &w.isNew); err != nil {
			return nil, err
		}
		w.detached, w.unborn = detached == 1, unborn == 1
		if len(commonDirs) == 0 || contains(commonDirs, common) {
			out = append(out, w)
		}
	}
	return out, rows.Err()
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func short(oid string) string {
	if len(oid) > 7 {
		return oid[:7]
	}
	return oid
}

var kindTypes = map[string]model.ActivityType{
	gitsrc.KindSave: model.ActivitySave, gitsrc.KindStartup: model.ActivitySave, gitsrc.KindResume: model.ActivitySave,
	gitsrc.KindStage: model.ActivityStage, gitsrc.KindCommit: model.ActivityCommit, gitsrc.KindHead: model.ActivityHead,
	gitsrc.KindGap: model.ActivityGap, "agent": model.ActivityAgent,
}

// sourceOf maps a stored source to the model's: an agent when one was
// attributed, else unknown (git and fs observations do not know who).
func sourceOf(source string) model.Source {
	switch source {
	case "claude":
		return model.SourceClaude
	case "codex":
		return model.SourceCodex
	}
	return model.SourceUnknown
}

func (s *Store) loadWorktree(ctx context.Context, w loadWT, cutoff int64, max int) (model.Update, []Review, error) {
	hdr := model.Worktree{ID: w.key, Project: w.project, Path: w.path, Linked: w.path != w.toplevel,
		Branch: w.branch, Head: short(w.head), Detached: w.detached, Unborn: w.unborn, New: w.isNew}
	if w.detached {
		hdr.Branch = "(detached)"
	}
	if max <= 0 {
		max = 1000
	}
	type obs struct {
		id        int64
		a         model.Activity
		commitOID string
	}
	var list []obs
	loaded := map[int64]bool{}
	scanObs := func(query string, args ...any) error {
		rows, err := s.r.QueryContext(ctx, `
		SELECT id, key, kind, source, start, "end", summary, coalesce(head_kind, ''), coalesce(commit_oid, ''), attribution
		FROM observations `+query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var o obs
			var kind, source, attribution string
			var start, end int64
			if err := rows.Scan(&o.id, &o.a.ID, &kind, &source, &start, &end, &o.a.Summary, &o.a.HeadKind, &o.commitOID, &attribution); err != nil {
				return err
			}
			if loaded[o.id] {
				continue
			}
			loaded[o.id] = true
			o.a.Worktree, o.a.Type, o.a.Source = w.key, kindTypes[kind], sourceOf(source)
			o.a.Start, o.a.End = time.Unix(0, start), time.Unix(0, end)
			if o.a.Type != model.ActivityGap && o.a.Type != model.ActivityHead {
				o.a.Attribution = model.Attribution(attribution)
			}
			if o.a.Type == model.ActivitySave || o.a.Type == model.ActivityStage {
				o.a.Saves = []time.Time{o.a.End}
			}
			if o.a.Type == model.ActivityCommit {
				o.a.CommitSHA = short(o.commitOID)
			}
			list = append(list, o)
		}
		return rows.Err()
	}
	if err := scanObs(`WHERE worktree_id = ? AND "end" >= ? ORDER BY "end" DESC, id DESC LIMIT ?`, w.id, cutoff, max); err != nil {
		return model.Update{}, nil, err
	}
	// The enrollment backfill is listed at commit dates but was observed at
	// enrollment: it comes back whatever its age and the window's cap.
	if err := scanObs(`WHERE worktree_id = ? AND id IN (SELECT observation_id FROM worktree_commits
		WHERE worktree_id = ? AND backfilled = 1 AND observation_id IS NOT NULL)`, w.id, w.id); err != nil {
		return model.Update{}, nil, err
	}
	sort.SliceStable(list, func(i, j int) bool { // oldest first
		if !list[i].a.End.Equal(list[j].a.End) {
			return list[i].a.End.Before(list[j].a.End)
		}
		return list[i].id < list[j].id
	})
	byID := make(map[int64]*model.Activity, len(list))
	for i := range list {
		byID[list[i].id] = &list[i].a
	}
	interactions, err := s.linkTurns(ctx, w, cutoff, byID)
	if err != nil {
		return model.Update{}, nil, err
	}

	versions := map[string]gitsrc.StoredVersion{}
	addVersions := func(query string, args ...any) error {
		rows, err := s.r.QueryContext(ctx, `SELECT `+versionColumns+` FROM file_versions f JOIN worktrees w ON w.id = f.worktree_id `+query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			v, err := scanVersion(rows)
			if err != nil {
				return err
			}
			versions[v.ID] = v
		}
		return rows.Err()
	}
	if err := addVersions(`WHERE f.worktree_id = ? AND (f.observed_at >= ?
		OR f.id IN (SELECT latest_version_id FROM tracker_paths WHERE worktree_id = ?)
		OR f.id IN (SELECT version_id FROM review_pointers WHERE worktree_id = ?))`, w.id, cutoff, w.id, w.id); err != nil {
		return model.Update{}, nil, err
	}
	commits := map[string]model.Commit{}
	var events []model.Event
	for i := range list {
		o := &list[i]
		vrows, err := s.r.QueryContext(ctx, `SELECT f.key, f.path FROM observation_versions ov JOIN file_versions f ON f.id = ov.version_id
			WHERE ov.observation_id = ? ORDER BY f.id`, o.id)
		if err != nil {
			return model.Update{}, nil, err
		}
		var keys []string
		for vrows.Next() {
			var k, p string
			if err := vrows.Scan(&k, &p); err != nil {
				vrows.Close()
				return model.Update{}, nil, err
			}
			o.a.VersionIDs, o.a.Files = append(o.a.VersionIDs, k), append(o.a.Files, p)
			if _, ok := versions[k]; !ok {
				keys = append(keys, k)
			}
		}
		vrows.Close()
		for _, k := range keys {
			if v, ok, err := storedVersion(ctx, s.r, k); err != nil {
				return model.Update{}, nil, err
			} else if ok {
				versions[k] = v
			}
		}
		if o.commitOID != "" && o.a.Type == model.ActivityCommit {
			c, err := s.loadCommit(ctx, w, o.commitOID)
			if err != nil {
				return model.Update{}, nil, err
			}
			commits[o.commitOID] = c
			for _, f := range c.Files {
				o.a.Files = append(o.a.Files, f.Path)
			}
		}
	}
	// Every restored path shows its real latest version (and so its
	// terminal state): an older one loaded through a review pointer or an
	// activity must not stand in for it, pending again.
	paths := map[string]bool{}
	for _, v := range versions {
		paths[v.Path] = true
	}
	for p := range paths {
		if err := addVersions(`WHERE f.worktree_id = ? AND f.path = ? ORDER BY f.seq DESC LIMIT 1`, w.id, p); err != nil {
			return model.Update{}, nil, err
		}
	}
	// Unseen commits, in the order they were observed.
	urows, err := s.r.QueryContext(ctx, `SELECT wc.oid FROM worktree_commits wc LEFT JOIN observations o ON o.id = wc.observation_id
		WHERE wc.worktree_id = ? AND wc.seen = 0 ORDER BY coalesce(o."end", 0), coalesce(o.id, 0)`, w.id)
	if err != nil {
		return model.Update{}, nil, err
	}
	var unseen []string
	for urows.Next() {
		var oid string
		if err := urows.Scan(&oid); err != nil {
			urows.Close()
			return model.Update{}, nil, err
		}
		unseen = append(unseen, oid)
	}
	urows.Close()
	for _, oid := range unseen {
		if _, ok := commits[oid]; !ok {
			c, err := s.loadCommit(ctx, w, oid)
			if err != nil {
				return model.Update{}, nil, err
			}
			commits[oid] = c
		}
		hdr.UnseenCommits = append(hdr.UnseenCommits, short(oid))
	}

	vkeys := make([]string, 0, len(versions))
	for k := range versions {
		vkeys = append(vkeys, k)
	}
	sort.Strings(vkeys)
	for _, k := range vkeys {
		v := versions[k].Model()
		events = append(events, model.Event{Version: &v, Restored: true})
	}
	for i := range interactions {
		events = append(events, model.Event{Interaction: &interactions[i], Restored: true})
	}
	attached := map[string]bool{}
	for _, o := range list {
		e := model.Event{Activity: o.a, Restored: true}
		if c, ok := commits[o.commitOID]; ok && o.a.Type == model.ActivityCommit && !attached[o.commitOID] {
			e.Commit, attached[o.commitOID] = &c, true
		}
		events = append(events, e)
	}
	for oid, c := range commits {
		if !attached[oid] {
			c := c
			events = append(events, model.Event{Commit: &c, Restored: true})
		}
	}
	if w.hasState {
		drows, err := s.r.QueryContext(ctx, `SELECT t.path FROM tracker_paths t JOIN file_versions f ON f.id = t.latest_version_id
			WHERE t.worktree_id = ? AND f.at_startup = 1 ORDER BY t.path`, w.id)
		if err != nil {
			return model.Update{}, nil, err
		}
		for drows.Next() {
			var p string
			if err := drows.Scan(&p); err != nil {
				drows.Close()
				return model.Update{}, nil, err
			}
			hdr.DirtyAtStart = append(hdr.DirtyAtStart, p)
		}
		drows.Close()
	}

	var reviews []Review
	rrows, err := s.r.QueryContext(ctx, `SELECT rp.path, f.key FROM review_pointers rp JOIN file_versions f ON f.id = rp.version_id
		WHERE rp.worktree_id = ?`, w.id)
	if err != nil {
		return model.Update{}, nil, err
	}
	defer rrows.Close()
	for rrows.Next() {
		var r Review
		if err := rrows.Scan(&r.Path, &r.Version); err != nil {
			return model.Update{}, nil, err
		}
		r.Worktree = w.key
		reviews = append(reviews, r)
	}
	return model.Update{Worktree: hdr, Events: events}, reviews, rrows.Err()
}

// loadCommit reads a recorded commit as the UI shows it, patches lazy.
func (s *Store) loadCommit(ctx context.Context, w loadWT, oid string) (model.Commit, error) {
	c := model.Commit{SHA: short(oid), Worktree: w.key}
	var at int64
	var parents string
	var backfilled int
	err := s.r.QueryRowContext(ctx, `
		SELECT c.subject, c.author, c.author_time, c.parents, coalesce(wc.backfilled, 0)
		FROM commits c LEFT JOIN worktree_commits wc ON wc.oid = c.oid AND wc.worktree_id = ?
		WHERE c.repo_id = ? AND c.oid = ?`, w.id, w.repoID, oid).Scan(&c.Subject, &c.Author, &at, &parents, &backfilled)
	if errors.Is(err, sql.ErrNoRows) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	c.Time, c.Backfilled = time.Unix(0, at), backfilled == 1
	for _, p := range strings.Fields(parents) {
		c.Parents = append(c.Parents, short(p))
	}
	rows, err := s.r.QueryContext(ctx, `SELECT path FROM commit_files WHERE repo_id = ? AND oid = ? ORDER BY rowid`, w.repoID, oid)
	if err != nil {
		return c, err
	}
	defer rows.Close()
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return c, err
		}
		c.Files = append(c.Files, model.FilePatch{Path: p, Diff: model.Diff{Lazy: true}})
	}
	return c, rows.Err()
}
