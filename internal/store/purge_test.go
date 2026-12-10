package store

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// tableCounts is the row count of every history table.
func tableCounts(h *hist) map[string]int64 {
	out := map[string]int64{}
	for _, tbl := range []string{"repos", "worktrees", "observations", "file_versions", "blobs", "commits", "review_pointers", "worktree_commits"} {
		out[tbl] = h.count(`SELECT count(*) FROM ` + tbl)
	}
	return out
}

func fileHas(t *testing.T, path string, marker []byte) bool {
	t.Helper()
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return false
	}
	if err != nil {
		t.Fatal(err)
	}
	return bytes.Contains(b, marker)
}

func TestPurgeAllDryRunThenApply(t *testing.T) {
	s := openTest(t)
	h := newHist(t, s, "proj")
	other := newHist(t, s, "other")
	rnd := make([]byte, 16)
	rand.Read(rnd)
	marker := []byte("SNAPSHOT-MARKER-" + hex.EncodeToString(rnd))
	secret := append(noise(t, 1024), marker...) // incompressible: stored raw
	v1 := h.version("a.go", 1, t0, "uncommitted", secret)
	h.version("a.go", 2, t0, "uncommitted", noise(t, 1<<20))
	h.review("a.go", v1)
	h.observe("save", t0, v1)
	h.commit("abc", h.observe("commit", t0))
	other.version("b.go", 1, t0, "uncommitted", noise(t, 1<<20))
	if !fileHas(t, s.Path(), marker) && !fileHas(t, s.Path()+"-wal", marker) {
		t.Fatal("marker not in the database files before purge")
	}
	sizeBefore := s.Size()
	countsBefore := tableCounts(h)
	bytesBefore := h.checkBlobBytes()

	dry, err := s.Purge(h.ctx, PurgeScope{}, false)
	if err != nil {
		t.Fatal(err)
	}
	if want := (PurgeSummary{Worktrees: 2, Observations: 2, Versions: 3, Commits: 1, Blobs: 3, BlobBytes: bytesBefore}); dry != want {
		t.Errorf("dry run = %+v, want %+v", dry, want)
	}
	if got := tableCounts(h); !equalCounts(got, countsBefore) || h.checkBlobBytes() != bytesBefore {
		t.Errorf("dry run changed rows: %v → %v", countsBefore, got)
	}

	sum, err := s.Purge(h.ctx, PurgeScope{}, true)
	if err != nil || sum != dry {
		t.Fatalf("apply = %+v, %v; want dry-run summary %+v", sum, err, dry)
	}
	if err := s.Compact(h.ctx); err != nil {
		t.Fatal(err)
	}
	got := tableCounts(h)
	for tbl, n := range got {
		if want := int64(0); tbl == "repos" {
			if n != 2 {
				t.Errorf("repos = %d, want 2 (registry kept)", n)
			}
		} else if n != want {
			t.Errorf("%s = %d after purge --all, want 0", tbl, n)
		}
	}
	if h.checkBlobBytes() != 0 {
		t.Error("blob bytes not 0")
	}
	if s.Size() >= sizeBefore/4 {
		t.Errorf("db did not shrink: %d → %d", sizeBefore, s.Size())
	}
	for _, f := range []string{s.Path(), s.Path() + "-wal"} {
		if fileHas(t, f, marker) {
			t.Errorf("%s still holds the snapshot bytes", f)
		}
	}
	s.Close()
	for _, f := range []string{s.Path(), s.Path() + "-wal"} {
		if fileHas(t, f, marker) {
			t.Errorf("%s still holds the snapshot bytes after close", f)
		}
	}
}

func equalCounts(a, b map[string]int64) bool {
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return len(a) == len(b)
}

func TestPurgeScopes(t *testing.T) {
	day := 24 * time.Hour
	setup := func(t *testing.T) (*Store, *hist, *hist) {
		s := openTest(t)
		h := newHist(t, s, "proj")
		other := newHist(t, s, "other")
		old := h.version("a.go", 1, t0.Add(-10*day), "uncommitted", noise(t, 100))
		h.version("a.go", 2, t0, "uncommitted", noise(t, 100))
		h.review("a.go", old)
		h.observe("save", t0.Add(-10*day), old)
		other.version("b.go", 1, t0.Add(-10*day), "uncommitted", noise(t, 100))
		return s, h, other
	}

	t.Run("repo with registry", func(t *testing.T) {
		s, h, other := setup(t)
		sum, err := s.Purge(h.ctx, PurgeScope{RepoID: h.repo, Registry: true}, true)
		if err != nil {
			t.Fatal(err)
		}
		if sum.Repos != 1 || sum.Worktrees != 1 || sum.Versions != 2 || sum.Blobs != 2 {
			t.Errorf("summary %+v", sum)
		}
		if n := h.count(`SELECT count(*) FROM file_versions WHERE worktree_id = ?`, other.wt); n != 1 {
			t.Errorf("other repo versions = %d, want 1", n)
		}
		if n := h.count(`SELECT count(*) FROM repos`); n != 1 {
			t.Errorf("repos = %d, want 1", n)
		}
		h.checkBlobBytes()
	})

	t.Run("older than", func(t *testing.T) {
		s, h, _ := setup(t)
		sum, err := s.Purge(h.ctx, PurgeScope{Before: t0.Add(-day)}, true)
		if err != nil {
			t.Fatal(err)
		}
		if sum.Versions != 2 || sum.Observations != 1 || sum.Blobs != 2 {
			t.Errorf("summary %+v", sum)
		}
		if n := h.count(`SELECT count(*) FROM file_versions`); n != 1 {
			t.Errorf("versions left = %d, want 1", n)
		}
		if n := h.count(`SELECT count(*) FROM review_pointers`); n != 0 {
			t.Errorf("pointer to a purged version kept")
		}
		h.checkBlobBytes()
	})

	t.Run("snapshots only", func(t *testing.T) {
		s, h, other := setup(t)
		sum, err := s.Purge(h.ctx, PurgeScope{RepoID: other.repo, SnapshotsOnly: true}, true)
		if err != nil {
			t.Fatal(err)
		}
		if sum.Evicted != 1 || sum.Versions != 0 || sum.Blobs != 1 {
			t.Errorf("summary %+v", sum)
		}
		if n := h.count(`SELECT count(*) FROM file_versions WHERE snapshot = 'evicted'`); n != 1 {
			t.Errorf("evicted = %d, want 1", n)
		}
		if n := h.count(`SELECT count(*) FROM file_versions`); n != 3 {
			t.Errorf("versions = %d, want 3 (rows kept)", n)
		}
		h.checkBlobBytes()
	})

	t.Run("registry needs whole history", func(t *testing.T) {
		s, h, _ := setup(t)
		if _, err := s.Purge(h.ctx, PurgeScope{Before: t0, Registry: true}, false); err == nil {
			t.Error("want error")
		}
	})
}

// Purge deletes migration backups too: each is a full copy of the history,
// snapshot bytes included.
func TestPurgeDeletesMigrationBackups(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "repolens.db")
	s, err := Open(path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	marker := []byte("SECRET_MARKER_backup_1234567890")
	if _, err := s.PutBlob(ctx, marker); err != nil {
		t.Fatal(err)
	}
	// A backup left by a failed migration (or an older RepoLens).
	if err := backup(ctx, s.w, path+".bak-v1"); err != nil {
		t.Fatal(err)
	}
	sum, err := s.Purge(ctx, PurgeScope{}, false)
	if err != nil || sum.Backups != 1 {
		t.Fatalf("dry run = %+v, %v; want 1 backup listed", sum, err)
	}
	if _, err := os.Stat(path + ".bak-v1"); err != nil {
		t.Fatalf("dry run deleted the backup: %v", err)
	}
	if _, err := s.Purge(ctx, PurgeScope{}, true); err != nil {
		t.Fatal(err)
	}
	if err := s.Compact(ctx); err != nil {
		t.Fatal(err)
	}
	ents, _ := os.ReadDir(filepath.Dir(path))
	for _, e := range ents {
		b, _ := os.ReadFile(filepath.Join(filepath.Dir(path), e.Name()))
		if bytes.Contains(b, marker) {
			t.Errorf("%s still holds purged bytes", e.Name())
		}
	}
}
