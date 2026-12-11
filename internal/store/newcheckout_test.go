package store

import (
	"context"
	"path/filepath"
	"testing"
	"testing/fstest"
	"time"

	"github.com/psfranchi/repolens/internal/model"
)

// A checkout first seen after its repository was already monitored (a
// worktree created since, e.g. by an agent while RepoLens was not running)
// is new: its initial content is a baseline, labelled [new worktree] rather than
// [dirty at start], and it stays new across restarts. The checkouts there
// when the repository was first monitored are not.
func TestNewCheckoutAfterRepoMonitored(t *testing.T) {
	dir := newRepo(t, map[string]string{"a.txt": "one\n"})
	g := newGate(t, dir)
	ups := g.start()
	if len(ups) != 1 || ups[0].Worktree.New {
		t.Fatalf("first run: %+v", ups)
	}
	g.stop()

	feat := filepath.Join(filepath.Dir(dir), "feat")
	gitIn(t, dir, "worktree", "add", "-q", "-b", "feat", feat)
	writeFile(t, feat, "notes.md", "draft\n")
	g.clk.advance(time.Hour)
	for run := 0; run < 2; run++ {
		ups = g.start()
		byPath := map[string]model.Worktree{}
		for _, u := range ups {
			byPath[u.Worktree.Path] = u.Worktree
		}
		if w := byPath[dir]; w.New {
			t.Errorf("run %d: main checkout marked new", run)
		}
		if w := byPath[feat]; !w.New {
			t.Errorf("run %d: worktree created since the last run not new: %+v", run, w)
		}
		if w, _ := g.st.Worktree(byPath[feat].ID); w == nil || !w.New || !equalStrings(w.DirtyAtStart, []string{"notes.md"}) {
			t.Errorf("run %d: state worktree = %+v, want new with its baseline", run, w)
		}
		g.stop()
		g.clk.advance(time.Minute)
	}
}

// Upgrading marks the checkouts first monitored in a later run than their
// repository's first as new.
func TestMigrateBackfillsNewCheckouts(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "data", "repolens.db")
	if err := prepareFile(path); err != nil {
		t.Fatal(err)
	}
	db := rawDB(t, path)
	v2 := fstest.MapFS{}
	for _, name := range []string{"0001_init.sql", "0002_agents.sql"} {
		q, err := embedded.ReadFile("migrations/" + name)
		if err != nil {
			t.Fatal(err)
		}
		v2[name] = &fstest.MapFile{Data: q}
	}
	if err := migrate(ctx, db, path, v2); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO repos(id, common_dir, name, toplevel, registered, added_at) VALUES (1, '/r/.git', 'r', '/r', 1, 1)`,
		`INSERT INTO runs(id, pid, version, started_at, heartbeat_at) VALUES (1, 1, 'v', 1, 1), (2, 1, 'v', 5, 5)`,
		`INSERT INTO worktrees(id, repo_id, path, gen, key, first_seen, last_seen) VALUES
			(1, 1, '/r', 1, 'r:main', 1, 1), (2, 1, '/r-old', 1, 'r:old', 1, 1), (3, 1, '/r-feat', 1, 'r:feat', 5, 5)`,
		`INSERT INTO coverage(worktree_id, run_id, start, last_seen) VALUES (1, 1, 1, 1), (2, 1, 1, 1), (1, 2, 5, 5), (2, 2, 5, 5), (3, 2, 5, 5)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	db.Close()
	s, err := Open(path, Options{Clock: func() time.Time { return t0 }})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	a := &agentDB{t: t, s: s, ctx: ctx}
	if got := a.str(`SELECT group_concat(key || '=' || new_checkout, ' ') FROM (SELECT key, new_checkout FROM worktrees ORDER BY id)`); got != "r:main=0 r:old=0 r:feat=1" {
		t.Errorf("after upgrade: %s", got)
	}
}
