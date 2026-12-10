package store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/psfranchi/repolens/internal/model"
)

// Privacy regressions from the M3 security review: excluded paths never get
// or show a frozen snapshot, and frozen diffs never touch $TMPDIR.

// A staged deletion of a tracked .env must not be shown (or written to a
// temporary file) as a frozen snapshot of its HEAD content.
func TestGateExcludedStagedDeletionNotFrozen(t *testing.T) {
	dir := newRepo(t, map[string]string{"a.txt": "one\n", ".env": "SECRET=hunter2\n"})
	gitIn(t, dir, "rm", "-q", ".env")
	g := newGate(t, dir)
	g.start()
	d := g.diff(g.latest(".env"), model.SideStaged)
	if strings.HasPrefix(d.Tag, "frozen") {
		t.Fatalf("excluded staged deletion shown frozen: %+v", d)
	}
	if d.Unavailable == "" && d.Tag != "live · not stored" {
		t.Fatalf("tag = %q, want live · not stored", d.Tag)
	}
}

// Bytes cached through an allowed path must not be linked to an excluded
// one that stages the same blob (git_blobs deduplication).
func TestGateExcludedNeverLinksStoredIndexBlob(t *testing.T) {
	dir := newRepo(t, map[string]string{"a.txt": "one\n"})
	writeFile(t, dir, "notes.txt", "SECRET=hunter2\n")
	gitIn(t, dir, "add", "notes.txt")
	g := newGate(t, dir)
	g.start()
	if n := g.count(`SELECT count(*) FROM file_versions WHERE path = 'notes.txt' AND index_hash IS NOT NULL`); n != 1 {
		t.Fatalf("allowed path did not seed the cache: %d", n)
	}
	gitIn(t, dir, "mv", "notes.txt", ".env")
	g.poll()
	if n := g.count(`SELECT count(*) FROM file_versions WHERE path = '.env' AND (index_hash IS NOT NULL OR work_hash IS NOT NULL)`); n != 0 {
		t.Fatalf("%d .env versions linked to stored bytes", n)
	}
	if d := g.diff(g.latest(".env"), model.SideStaged); strings.HasPrefix(d.Tag, "frozen") {
		t.Fatalf("excluded path shown frozen: %+v", d)
	}
}

// Upper-case and newly defaulted sensitive names store no content.
func TestGateSensitiveNamesNotStored(t *testing.T) {
	dir := newRepo(t, map[string]string{"a.txt": "one\n"})
	writeFile(t, dir, ".ENV", "SECRET=UPPER_hunter2\n")
	writeFile(t, dir, "terraform.tfstate.backup", "TFSTATE_hunter2\n")
	writeFile(t, dir, ".envrc", "export ENVRC_hunter2=1\n")
	g := newGate(t, dir)
	g.start()
	if n := g.count(`SELECT count(*) FROM file_versions WHERE snapshot != 'excluded' OR work_hash IS NOT NULL OR index_hash IS NOT NULL`); n != 0 {
		t.Fatalf("%d sensitive versions stored content", n)
	}
	g.stop()
	for _, name := range []string{"repolens.db", "repolens.db-wal"} {
		b, _ := os.ReadFile(filepath.Join(filepath.Dir(g.db), name))
		if strings.Contains(string(b), "hunter2") {
			t.Fatalf("%s holds a sensitive marker", name)
		}
	}
}

// Frozen diffs write their two sides under the data directory, not $TMPDIR
// (which may be shared or inside a monitored checkout).
func TestGateFrozenDiffAvoidsTMPDIR(t *testing.T) {
	dir := newRepo(t, map[string]string{"a.txt": "one\n"})
	writeFile(t, dir, "a.txt", "two\n")
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing"))
	g := newGate(t, dir)
	g.start()
	d := g.diff(g.latest("a.txt"), model.SideUnstaged)
	if hunks(d) != "-one\n+two\n" || !strings.HasPrefix(d.Tag, "frozen ") {
		t.Fatalf("frozen diff with an unusable TMPDIR = %+v", d)
	}
}
