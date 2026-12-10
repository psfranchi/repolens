package store

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// hist inserts history rows directly for one worktree.
type hist struct {
	t    *testing.T
	s    *Store
	ctx  context.Context
	repo int64
	wt   int64
	n    int // observations inserted, for unique keys
}

func newHist(t *testing.T, s *Store, name string) *hist {
	t.Helper()
	ctx := context.Background()
	repo, err := s.UpsertRepo(ctx, "/src/"+name+"/.git", name, "/src/"+name, true)
	if err != nil {
		t.Fatal(err)
	}
	e, err := s.EnrollWorktree(ctx, repo, "/src/"+name, name+"@/src/"+name)
	if err != nil {
		t.Fatal(err)
	}
	return &hist{t: t, s: s, ctx: ctx, repo: repo, wt: e.ID}
}

func (h *hist) exec(fn func(tx *sql.Tx) error) {
	h.t.Helper()
	if err := h.s.do(h.ctx, fn); err != nil {
		h.t.Fatal(err)
	}
}

// version stores a file version whose working side is content.
func (h *hist) version(path string, seq int, at time.Time, state string, content []byte) int64 {
	h.t.Helper()
	var id int64
	h.exec(func(tx *sql.Tx) error {
		hash, err := h.s.putBlob(h.ctx, tx, content)
		if err != nil {
			return err
		}
		return tx.QueryRowContext(h.ctx, `
			INSERT INTO file_versions(key, worktree_id, path, seq, observed_at, state, work_hash, snapshot, size)
			VALUES (?, ?, ?, ?, ?, ?, ?, 'stored', ?) RETURNING id`,
			fmt.Sprintf("%d:%s#%d", h.wt, path, seq), h.wt, path, seq, unixNano(at), state, hash, len(content)).Scan(&id)
	})
	return id
}

func (h *hist) observe(kind string, end time.Time, versions ...int64) int64 {
	h.t.Helper()
	var id int64
	h.n++
	h.exec(func(tx *sql.Tx) error {
		err := tx.QueryRowContext(h.ctx, `
			INSERT INTO observations(key, worktree_id, kind, source, observed_at, start, "end")
			VALUES (?, ?, ?, 'git', ?, ?, ?) RETURNING id`,
			fmt.Sprintf("%d:obs%d", h.wt, h.n), h.wt, kind, unixNano(end), unixNano(end), unixNano(end)).Scan(&id)
		for _, v := range versions {
			if err == nil {
				_, err = tx.ExecContext(h.ctx, `INSERT INTO observation_versions VALUES (?, ?)`, id, v)
			}
		}
		return err
	})
	return id
}

func (h *hist) review(path string, version int64) {
	h.exec(func(tx *sql.Tx) error {
		_, err := tx.ExecContext(h.ctx, `INSERT INTO review_pointers VALUES (?, ?, ?, ?)`, h.wt, path, version, unixNano(t0))
		return err
	})
}

func (h *hist) dirty(path string, latest int64) {
	h.exec(func(tx *sql.Tx) error {
		_, err := tx.ExecContext(h.ctx, `INSERT INTO tracker_paths(worktree_id, path, latest_version_id) VALUES (?, ?, ?)`, h.wt, path, latest)
		return err
	})
}

func (h *hist) commit(oid string, observation int64) {
	h.exec(func(tx *sql.Tx) error {
		_, err := tx.ExecContext(h.ctx, `INSERT INTO commits(repo_id, oid) VALUES (?, ?)`, h.repo, oid)
		if err == nil {
			_, err = tx.ExecContext(h.ctx, `INSERT INTO worktree_commits(worktree_id, oid, observation_id, seen) VALUES (?, ?, ?, 1)`, h.wt, oid, observation)
		}
		return err
	})
}

func (h *hist) exists(table string, id int64) bool {
	h.t.Helper()
	var ok bool
	if err := h.s.r.QueryRowContext(h.ctx, `SELECT EXISTS (SELECT 1 FROM `+table+` WHERE id = ?)`, id).Scan(&ok); err != nil {
		h.t.Fatal(err)
	}
	return ok
}

func (h *hist) count(query string, args ...any) int64 {
	h.t.Helper()
	var n int64
	if err := h.s.r.QueryRowContext(h.ctx, query, args...).Scan(&n); err != nil {
		h.t.Fatal(err)
	}
	return n
}

// checkBlobBytes asserts meta.blob_bytes equals the stored blob sizes.
func (h *hist) checkBlobBytes() int64 {
	h.t.Helper()
	got, err := h.s.BlobBytes(h.ctx)
	if err != nil {
		h.t.Fatal(err)
	}
	if want := h.count(`SELECT coalesce(sum(stored_size), 0) FROM blobs`); got != want {
		h.t.Errorf("meta.blob_bytes = %d, blobs sum to %d", got, want)
	}
	return got
}

// noise is incompressible, so it is stored raw at exactly n bytes.
func noise(t *testing.T, n int) []byte {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return b
}

func TestRetention(t *testing.T) {
	s := openTest(t)
	h := newHist(t, s, "proj")
	day := 24 * time.Hour
	old, mid, recent := t0.Add(-40*day), t0.Add(-20*day), t0.Add(-day)
	shared := noise(t, 300)

	// settled path: every old version goes, even the unreviewed one
	a1 := h.version("a.go", 1, old, "uncommitted", noise(t, 100))
	a2 := h.version("a.go", 2, old, StateCommitted, noise(t, 100))
	// pending path: reviewed superseded v1 goes; the pointed-at v2 and the
	// dirty latest v3 stay
	b1 := h.version("b.go", 1, old, "uncommitted", noise(t, 100))
	b2 := h.version("b.go", 2, old, "uncommitted", noise(t, 100))
	b3 := h.version("b.go", 3, old, "staged", noise(t, 100))
	h.review("b.go", b2)
	h.dirty("b.go", b3)
	// pending path, nothing reviewed: everything stays
	c1 := h.version("c.go", 1, old, "uncommitted", shared)
	c2 := h.version("c.go", 2, old, "uncommitted", noise(t, 100))
	// settled but recent: stays
	d1 := h.version("d.go", 1, recent, StateResolved, noise(t, 100))
	// a deleted version sharing c1's blob must not take it along
	e1 := h.version("e.go", 1, old, StateResolved, shared)

	obsA := h.observe("save", old, a1, a2)
	obsC := h.observe("save", old, c1)
	obsMixed := h.observe("save", old, a1, c2) // keeps a surviving version
	gapOld := h.observe("gap", old)
	gapYoung := h.observe("gap", mid) // older than retention, younger than 30 d
	headMid := h.observe("head", mid)
	commitObs := h.observe("commit", old)
	h.commit("abc123", commitObs)
	before := h.checkBlobBytes()

	res, err := s.Retention(h.ctx, t0, 10)
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[int64]bool{a1: false, a2: false, b1: false, b2: true, b3: true, c1: true, c2: true, d1: true, e1: false} {
		if got := h.exists("file_versions", id); got != want {
			t.Errorf("version %d exists = %v, want %v", id, got, want)
		}
	}
	for id, want := range map[int64]bool{obsA: false, obsC: true, obsMixed: true, gapOld: false, gapYoung: true, headMid: false, commitObs: true} {
		if got := h.exists("observations", id); got != want {
			t.Errorf("observation %d exists = %v, want %v", id, got, want)
		}
	}
	if res.Versions != 4 || res.Observations != 3 || res.Blobs != 3 {
		t.Errorf("result = %+v, want 4 versions, 3 observations, 3 blobs", res)
	}
	if n := h.count(`SELECT count(*) FROM review_pointers`); n != 1 {
		t.Errorf("review pointers = %d, want 1", n)
	}
	if n := h.count(`SELECT count(*) FROM commits`) + h.count(`SELECT count(*) FROM worktree_commits`); n != 2 {
		t.Errorf("commit rows = %d, want 2", n)
	}
	if _, err := s.Blob(h.ctx, HashBytes(shared)); err != nil {
		t.Errorf("shared blob: %v", err)
	}
	after := h.checkBlobBytes()
	if before-after != res.BlobBytes || res.BlobBytes != 300 {
		t.Errorf("blob bytes %d → %d, freed %d; want 300 freed", before, after, res.BlobBytes)
	}
	if n := h.count(`SELECT count(*) FROM blobs`); n != 5 {
		t.Errorf("blobs left = %d, want 5", n)
	}

	// idempotent; 0 days disables
	if res, err := s.Retention(h.ctx, t0, 10); err != nil || res != (RetentionResult{}) {
		t.Errorf("second run = %+v, %v", res, err)
	}
	if res, err := s.Retention(h.ctx, t0.Add(1000*day), 0); err != nil || res != (RetentionResult{}) {
		t.Errorf("disabled run = %+v, %v", res, err)
	}
}

func TestEnforceBudgetOrder(t *testing.T) {
	s := openTest(t)
	h := newHist(t, s, "proj")
	at := func(m int) time.Time { return t0.Add(time.Duration(m) * time.Minute) }

	// settled path p; pending path q with v1 reviewed. Expected eviction
	// order: p1 (superseded, settled), q1 (reviewed superseded), q2 (any
	// superseded), p2 (latest of a settled path), q3 (latest, pending).
	q1 := h.version("q.go", 1, at(1), "uncommitted", noise(t, 1000))
	q2 := h.version("q.go", 2, at(2), "uncommitted", noise(t, 1000))
	p1 := h.version("p.go", 1, at(3), "uncommitted", noise(t, 1000))
	q3 := h.version("q.go", 3, at(4), "uncommitted", noise(t, 1000))
	p2 := h.version("p.go", 2, at(5), StateCommitted, noise(t, 1000))
	h.review("q.go", q1)
	if got := h.checkBlobBytes(); got != 5000 {
		t.Fatalf("blob bytes = %d, want 5000", got)
	}

	if res, err := s.EnforceBudget(h.ctx, 5000); err != nil || res != (BudgetResult{}) {
		t.Errorf("within budget: %+v, %v", res, err)
	}
	steps := []struct {
		budget  int64
		evicted []int64
		latest  bool
	}{
		{4500, []int64{p1}, false},
		{2000, []int64{q1, q2}, false},
		{1000, []int64{p2}, true},
		{1, []int64{q3}, true},
	}
	gone := map[int64]bool{}
	for _, st := range steps {
		res, err := s.EnforceBudget(h.ctx, st.budget)
		if err != nil {
			t.Fatal(err)
		}
		if res.Evicted != int64(len(st.evicted)) || res.LatestEvicted != st.latest || res.OverBudget {
			t.Errorf("budget %d: %+v, want %d evicted, latest %v", st.budget, res, len(st.evicted), st.latest)
		}
		for _, id := range st.evicted {
			gone[id] = true
		}
		for _, id := range []int64{q1, q2, p1, q3, p2} {
			var snap string
			var hash sql.NullString
			if err := s.r.QueryRowContext(h.ctx, `SELECT snapshot, work_hash FROM file_versions WHERE id = ?`, id).Scan(&snap, &hash); err != nil {
				t.Fatal(err)
			}
			if gone[id] != (snap == "evicted" && !hash.Valid) {
				t.Errorf("budget %d: version %d snapshot %s hash %v, evicted want %v", st.budget, id, snap, hash.Valid, gone[id])
			}
		}
		if got, want := h.checkBlobBytes(), int64(5000-1000*len(gone)); got != want {
			t.Errorf("budget %d: blob bytes %d, want %d", st.budget, got, want)
		}
	}
}

func TestEnforceBudgetSharedBlob(t *testing.T) {
	s := openTest(t)
	h := newHist(t, s, "proj")
	shared := noise(t, 1000)
	h.version("a.go", 1, t0, "uncommitted", shared)
	h.version("a.go", 2, t0.Add(time.Minute), "uncommitted", noise(t, 1000))
	h.version("b.go", 1, t0.Add(2*time.Minute), "uncommitted", shared)
	// evicting a.go v1 frees nothing while b.go v1 still holds the blob, so
	// eviction continues
	res, err := s.EnforceBudget(h.ctx, 1500)
	if err != nil {
		t.Fatal(err)
	}
	if res.Evicted < 2 || res.Blobs != 1 || h.checkBlobBytes() > 1500 {
		t.Errorf("result %+v", res)
	}
}

// Evicted snapshot bytes leave the files during the session: the WAL
// would otherwise keep them until some later checkpoint.
func TestEvictionLeavesNoBytesInWAL(t *testing.T) {
	s := openTest(t)
	h := newHist(t, s, "proj")
	marker := []byte("EVICTED_MARKER_0123456789")
	content := append(noise(t, 1000), marker...)
	h.version("a.go", 1, t0, StateCommitted, content)
	h.version("a.go", 2, t0.Add(time.Minute), StateCommitted, noise(t, 1000))
	if res, err := s.EnforceBudget(h.ctx, 1500); err != nil || res.Evicted == 0 {
		t.Fatalf("evict: %+v, %v", res, err)
	}
	for _, f := range []string{s.Path(), s.Path() + "-wal"} {
		b, _ := os.ReadFile(f)
		if bytes.Contains(b, marker) {
			t.Errorf("%s still holds evicted bytes", filepath.Base(f))
		}
	}
}
