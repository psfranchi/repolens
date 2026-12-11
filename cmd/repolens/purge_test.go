package main

import (
	"database/sql"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/psfranchi/repolens/internal/agent"
	_ "modernc.org/sqlite"
)

// seedHistory gives every recorded worktree of the database one file
// version with a stored blob, inserted with plain SQL.
func seedHistory(t *testing.T, dbPath string, repo, path string, observedAt time.Time) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+dbPath+"?_pragma=foreign_keys(ON)&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var repoID int64
	if err := db.QueryRow(`SELECT id FROM repos WHERE name = ?`, repo).Scan(&repoID); err != nil {
		t.Fatal(err)
	}
	stmts := []struct {
		q    string
		args []any
	}{
		{`INSERT OR IGNORE INTO worktrees(repo_id, path, gen, key, first_seen, last_seen) VALUES (?, ?, 1, ?, 0, 0)`, []any{repoID, "/w/" + repo, repo}},
		{`INSERT INTO blobs(hash, size, stored_size, codec, data, created_at) VALUES (?, 5, 5, 'raw', ?, 0)`, []any{repo + path, []byte("hello")}},
		{`INSERT INTO meta(k, v) VALUES ('blob_bytes', 5) ON CONFLICT(k) DO UPDATE SET v = v + 5`, nil},
		{`INSERT INTO file_versions(key, worktree_id, path, seq, observed_at, state, work_hash, snapshot)
			VALUES (?, (SELECT id FROM worktrees WHERE key = ?), ?, 1, ?, 'uncommitted', ?, 'stored')`,
			[]any{repo + ":" + path, repo, path, observedAt.UnixNano(), repo + path}},
	}
	for _, s := range stmts {
		if _, err := db.Exec(s.q, s.args...); err != nil {
			t.Fatal(s.q, err)
		}
	}
}

func countRows(t *testing.T, dbPath, table string) int {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM ` + table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestPurgeCommand(t *testing.T) {
	h := newHarness(t)
	dir := t.TempDir()
	for _, name := range []string{"one", "two"} {
		if code := h.run("add", gitRepo(t, filepath.Join(dir, name))); code != 0 {
			t.Fatalf("add: %s", h.stderr.String())
		}
	}
	db := h.defaultDB()
	seedHistory(t, db, "one", "old.go", time.Now().Add(-48*time.Hour))
	seedHistory(t, db, "one", "new.go", time.Now())
	seedHistory(t, db, "two", "x.go", time.Now())

	for _, args := range [][]string{
		{"purge"},
		{"purge", "--all", "--repo", "one"},
		{"purge", "--older-than", "1d", "--include-registry"},
		{"purge", "--older-than", "-3d"},
		{"purge", "--older-than", "soon"},
		{"purge", "--repo", "nope"},
		{"purge", "extra"},
	} {
		if code := h.run(args...); code != 2 {
			t.Errorf("%v: exit %d, want 2", args, code)
		}
	}

	// dry run changes nothing
	if code := h.run("purge", "--older-than", "1d"); code != 0 {
		t.Fatalf("dry run: %s", h.stderr.String())
	}
	if out := h.stdout.String(); !strings.Contains(out, "would delete: 1 file versions, 1 snapshot blobs (5 B)") || !strings.Contains(out, "--yes") {
		t.Errorf("dry run output %q", out)
	}
	if n := countRows(t, db, "file_versions"); n != 3 {
		t.Errorf("versions after dry run = %d, want 3", n)
	}

	if code := h.run("purge", "--older-than", "1d", "--yes"); code != 0 || !strings.Contains(h.stdout.String(), "deleted: 1 file versions") {
		t.Fatalf("apply exit %d: %s%s", code, h.stdout.String(), h.stderr.String())
	}
	if n := countRows(t, db, "file_versions"); n != 2 {
		t.Errorf("versions = %d, want 2", n)
	}

	if code := h.run("purge", "--repo", "two", "--snapshots-only", "--yes"); code != 0 || !strings.Contains(h.stdout.String(), "1 evicted snapshots") {
		t.Errorf("snapshots-only: %s%s", h.stdout.String(), h.stderr.String())
	}

	// --all keeps the registry unless asked
	if code := h.run("purge", "--all", "--yes"); code != 0 {
		t.Fatalf("purge --all: %s", h.stderr.String())
	}
	if v, r := countRows(t, db, "file_versions"), countRows(t, db, "repos"); v != 0 || r != 2 {
		t.Errorf("after --all: versions %d repos %d, want 0 and 2", v, r)
	}
	if code := h.run("list"); code != 0 || !strings.Contains(h.stdout.String(), "one") {
		t.Errorf("registry lost: %s", h.stdout.String())
	}
	if code := h.run("purge", "--all", "--include-registry", "--yes"); code != 0 || !strings.Contains(h.stdout.String(), "2 repositories") {
		t.Errorf("--include-registry: %s%s", h.stdout.String(), h.stderr.String())
	}
	if n := countRows(t, db, "repos"); n != 0 {
		t.Errorf("repos = %d, want 0", n)
	}
}

func TestRemovePurge(t *testing.T) {
	h := newHarness(t)
	dir := t.TempDir()
	one := gitRepo(t, filepath.Join(dir, "one"))
	h.run("add", one)
	h.run("add", gitRepo(t, filepath.Join(dir, "two")))
	db := h.defaultDB()
	seedHistory(t, db, "one", "a.go", time.Now())
	seedHistory(t, db, "two", "b.go", time.Now())

	if code := h.run("remove", "--yes", "one"); code != 2 {
		t.Errorf("--yes without --purge: exit %d", code)
	}
	if code := h.run("remove", "--purge", "--yes", one); code != 0 || !strings.Contains(h.stdout.String(), "deleted: 1 repositories, 1 worktrees, 1 file versions") {
		t.Fatalf("remove --purge --yes exit %d: %s%s", code, h.stdout.String(), h.stderr.String())
	}
	if v, r := countRows(t, db, "file_versions"), countRows(t, db, "repos"); v != 1 || r != 1 {
		t.Errorf("versions %d repos %d, want 1 and 1 (other repo untouched)", v, r)
	}
}

func TestBadConfigRefusesLive(t *testing.T) {
	h := newHarness(t)
	repo := gitRepo(t, filepath.Join(t.TempDir(), "proj"))
	cfgDir := filepath.Join(h.env["HOME"], "cfg")
	h.env["XDG_CONFIG_HOME"] = cfgDir
	writeFile(t, filepath.Join(cfgDir, "repolens", "config.json"), `{"retention_days": -1}`)
	if code := h.run(repo); code != 2 || !strings.Contains(h.stderr.String(), "retention_days") {
		t.Errorf("exit %d: %s", code, h.stderr.String())
	}
	writeFile(t, filepath.Join(cfgDir, "repolens", "config.json"), `{"retention_days": 7}`)
	if code := h.run(repo); code != 0 {
		t.Errorf("valid config: exit %d: %s", code, h.stderr.String())
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// purge --all also deletes agent events still queued in the spool, its
// drain files and quarantine, so they cannot come back at the next
// monitor start; a dry run counts them; narrower purges leave them
// (release review #5).
func TestPurgeAllClearsQueuedEvents(t *testing.T) {
	h := newHarness(t)
	if code := h.run("add", gitRepo(t, filepath.Join(t.TempDir(), "one"))); code != 0 {
		t.Fatalf("add: %s", h.stderr.String())
	}
	spool := agent.SpoolIn(h.dataDir())
	queue := func() {
		ev := agent.Event{Provider: agent.Claude, SessionID: "s", TurnKey: "t", Kind: agent.KindPrompt, Cwd: "/w", RecvAt: time.Now(), Prompt: promptMarker}
		if _, err := spool.Append([]agent.Record{agent.NewRecord("claude", ev)}); err != nil {
			t.Fatal(err)
		}
	}
	queue()
	if _, err := spool.Drain(time.Now(), func([]agent.Record) error { return errors.New("busy") }); err == nil {
		t.Fatal("drain did not fail")
	}
	queue() // one drain file pending, one in the spool file
	writeFile(t, filepath.Join(spool.Dir, agent.QuarantineDir, "drain-00000000000000000001.jsonl"), promptMarker+"\n")
	holding := func() []string {
		var hits []string
		filepath.WalkDir(spool.Dir, func(p string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				if b, _ := os.ReadFile(p); strings.Contains(string(b), promptMarker) {
					hits = append(hits, p)
				}
			}
			return nil
		})
		return hits
	}
	if code := h.run("purge", "--older-than", "1d", "--yes"); code != 0 || len(holding()) != 3 {
		t.Fatalf("--older-than touched the queue: exit %d, %v", code, holding())
	}
	if code := h.run("purge", "--all"); code != 0 || !strings.Contains(h.stdout.String(), "would delete queued agent events: 3 events in 3 spool files") {
		t.Fatalf("dry run exit %d: %q", code, h.stdout.String())
	}
	if len(holding()) != 3 {
		t.Fatal("dry run deleted queued events")
	}
	if code := h.run("purge", "--all", "--yes"); code != 0 || !strings.Contains(h.stdout.String(), "deleted queued agent events: 3 events in 3 spool files") {
		t.Fatalf("apply exit %d: %q %q", code, h.stdout.String(), h.stderr.String())
	}
	if hits := holding(); len(hits) != 0 {
		t.Fatalf("queued text left after purge --all --yes: %v", hits)
	}
}
