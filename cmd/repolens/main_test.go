package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/psfranchi/repolens/internal/gitsrc"
	"github.com/psfranchi/repolens/internal/model"
	"github.com/psfranchi/repolens/internal/store"
)

// harness runs the command with stub UIs and an isolated environment.
type harness struct {
	t        *testing.T
	env      map[string]string
	fixtures []fixtureRun
	lives    []liveRun
	stdin    string // ingest
	stdout   bytes.Buffer
	stderr   bytes.Buffer
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	home := t.TempDir()
	return &harness{t: t, env: map[string]string{"HOME": home, "XDG_DATA_HOME": filepath.Join(home, "data")}}
}

func (h *harness) run(args ...string) int {
	h.stdout.Reset()
	h.stderr.Reset()
	c := cli{
		stdin:  strings.NewReader(h.stdin),
		stdout: &h.stdout, stderr: &h.stderr, env: func(k string) string { return h.env[k] },
		fixture: func(r fixtureRun) error { h.fixtures = append(h.fixtures, r); return nil },
		live:    func(r liveRun) error { h.lives = append(h.lives, r); return nil },
	}
	return c.run(args)
}

func (h *harness) defaultDB() string {
	return filepath.Join(h.env["XDG_DATA_HOME"], "repolens", "repolens.db")
}

// gitRepo makes a repository with one commit, isolated from user config.
func gitRepo(t *testing.T, dir string) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"init", "-q", "-b", "main"},
		{"-c", "user.name=T", "-c", "user.email=t@example.invalid", "commit", "-q", "--allow-empty", "-m", "init"},
	} {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return dir
}

func TestNoArgsEmptyRegistryPlaysDemo(t *testing.T) {
	h := newHarness(t)
	if code := h.run(); code != 0 {
		t.Fatalf("exit %d: %s", code, h.stderr.String())
	}
	if len(h.fixtures) != 1 || !h.fixtures[0].Demo || h.fixtures[0].Scenario.Name != "journey" || len(h.lives) != 0 {
		t.Fatalf("fixtures %+v lives %d, want one demo journey", h.fixtures, len(h.lives))
	}
	if exists(h.defaultDB()) || exists(filepath.Dir(h.defaultDB())) {
		t.Error("demo without a registry created the database")
	}
}

// NO_COLOR (set, non-empty) reaches the UI of fixture and live sessions.
func TestNoColorReachesTheUI(t *testing.T) {
	h := newHarness(t)
	repo := gitRepo(t, filepath.Join(t.TempDir(), "proj"))
	h.run("--scenario", "journey")
	h.env["NO_COLOR"] = "1"
	h.run("--scenario", "journey")
	if code := h.run(repo); code != 0 {
		t.Fatalf("live exit %d: %s", code, h.stderr.String())
	}
	if len(h.fixtures) != 2 || h.fixtures[0].NoColor || !h.fixtures[1].NoColor || len(h.lives) != 1 || !h.lives[0].NoColor {
		t.Fatalf("NoColor: fixtures %v %v, live %v", h.fixtures[0].NoColor, h.fixtures[len(h.fixtures)-1].NoColor, h.lives)
	}
}

func TestScenarioFlagForcesFixture(t *testing.T) {
	h := newHarness(t)
	repo := gitRepo(t, filepath.Join(t.TempDir(), "proj"))
	if code := h.run("add", repo); code != 0 {
		t.Fatalf("add exit %d: %s", code, h.stderr.String())
	}
	if code := h.run("--scenario", "journey"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.stderr.String())
	}
	if len(h.fixtures) != 1 || h.fixtures[0].Demo || len(h.lives) != 0 {
		t.Fatalf("fixtures %+v lives %d, want the named fixture, not demo", h.fixtures, len(h.lives))
	}
}

func TestRegistryAddListRemoveAndLiveRouting(t *testing.T) {
	h := newHarness(t)
	repo := gitRepo(t, filepath.Join(t.TempDir(), "proj"))
	if code := h.run("add", repo); code != 0 {
		t.Fatalf("add exit %d: %s", code, h.stderr.String())
	}
	if !strings.Contains(h.stdout.String(), "added proj") {
		t.Errorf("add output %q", h.stdout.String())
	}
	if fi, err := os.Stat(h.defaultDB()); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("db at default XDG path: %v %v", fi, err)
	}

	if code := h.run("list"); code != 0 {
		t.Fatalf("list exit %d: %s", code, h.stderr.String())
	}
	out := h.stdout.String()
	for _, want := range []string{"NAME", "proj", repo, "not yet scanned", "database: " + h.defaultDB()} {
		if !strings.Contains(out, want) {
			t.Errorf("list output lacks %q:\n%s", want, out)
		}
	}

	if code := h.run(); code != 0 {
		t.Fatalf("exit %d: %s", code, h.stderr.String())
	}
	if len(h.lives) != 1 || len(h.fixtures) != 0 || len(h.lives[0].Repos) != 1 || h.lives[0].Repos[0].Name != "proj" {
		t.Fatalf("lives %+v fixtures %d, want live on proj", h.lives, len(h.fixtures))
	}
	if h.lives[0].Store == nil {
		t.Error("live run got no store")
	}

	if code := h.run("remove", "nope"); code != 2 {
		t.Errorf("remove unknown exit %d", code)
	}
	if code := h.run("remove", "--purge", "proj"); code != 0 || !strings.Contains(h.stdout.String(), "would delete: 1 repositories") {
		t.Errorf("remove --purge (dry run) exit %d: %s%s", code, h.stdout.String(), h.stderr.String())
	}
	if code := h.run("remove", "proj"); code != 0 {
		t.Fatalf("remove exit %d: %s", code, h.stderr.String())
	}
	if code := h.run("list"); code != 0 || !strings.Contains(h.stdout.String(), "no repositories registered") {
		t.Errorf("list after remove: %d %q", code, h.stdout.String())
	}
	if code := h.run(); code != 0 || len(h.fixtures) != 1 || !h.fixtures[0].Demo {
		t.Errorf("no args after remove: exit %d fixtures %+v, want demo", code, h.fixtures)
	}

	// removing by path works too
	h.run("add", repo)
	if code := h.run("remove", repo); code != 0 {
		t.Errorf("remove by path exit %d: %s", code, h.stderr.String())
	}
}

func TestDBFlagAndEnv(t *testing.T) {
	h := newHarness(t)
	repo := gitRepo(t, filepath.Join(t.TempDir(), "proj"))
	custom := filepath.Join(t.TempDir(), "x", "custom.db")
	if code := h.run("--db", custom, "add", repo); code != 0 {
		t.Fatalf("exit %d: %s", code, h.stderr.String())
	}
	if !exists(custom) || exists(h.defaultDB()) {
		t.Error("--db not honoured")
	}
	if code := h.run("list", "--db", custom); code != 0 || !strings.Contains(h.stdout.String(), "proj") {
		t.Errorf("list --db: %d %q", code, h.stdout.String())
	}
	h.env["REPOLENS_DATA_DIR"] = filepath.Join(t.TempDir(), "rl")
	if code := h.run("add", repo); code != 0 {
		t.Fatal(h.stderr.String())
	}
	if !exists(filepath.Join(h.env["REPOLENS_DATA_DIR"], "repolens.db")) {
		t.Error("REPOLENS_DATA_DIR not honoured")
	}
}

func TestDataDirInsideCheckoutRefused(t *testing.T) {
	h := newHarness(t)
	repo := gitRepo(t, filepath.Join(t.TempDir(), "proj"))
	h.env["REPOLENS_DATA_DIR"] = filepath.Join(repo, ".repolens")
	for _, args := range [][]string{{"add", repo}, {repo}} {
		if code := h.run(args...); code != 2 || !strings.Contains(h.stderr.String(), "inside monitored checkout") {
			t.Errorf("%v: exit %d: %s", args, code, h.stderr.String())
		}
	}
	if exists(h.env["REPOLENS_DATA_DIR"]) {
		t.Error("data dir created inside the checkout")
	}
	if len(h.lives) != 0 {
		t.Error("live started")
	}
}

func TestWatchPathsRecordsWithoutRegistering(t *testing.T) {
	h := newHarness(t)
	repo := gitRepo(t, filepath.Join(t.TempDir(), "proj"))
	if code := h.run(repo); code != 0 {
		t.Fatalf("exit %d: %s", code, h.stderr.String())
	}
	if len(h.lives) != 1 {
		t.Fatalf("lives %d", len(h.lives))
	}
	s, err := store.Open(h.defaultDB(), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	repos, _ := s.Repos(context.Background())
	if len(repos) != 1 || repos[0].Registered {
		t.Errorf("repos = %+v, want one recorded, unregistered", repos)
	}
}

func TestSecondMonitorRefused(t *testing.T) {
	h := newHarness(t)
	repo := gitRepo(t, filepath.Join(t.TempDir(), "proj"))
	if err := ensureDataDir(h.defaultDB()); err != nil {
		t.Fatal(err)
	}
	// A running monitor has created (migrated) the database.
	s, err := store.Open(h.defaultDB(), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	l, err := store.AcquireLock(h.defaultDB())
	if err != nil {
		t.Fatal(err)
	}
	defer l.Release()
	if code := h.run(repo); code != 2 || !strings.Contains(h.stderr.String(), "already running (pid") {
		t.Errorf("exit %d: %s", code, h.stderr.String())
	}
	// registry commands do not take the lock
	if code := h.run("add", repo); code != 0 {
		t.Errorf("add while monitoring: exit %d: %s", code, h.stderr.String())
	}
	if code := h.run("list"); code != 0 {
		t.Errorf("list while monitoring: exit %d", code)
	}
	for _, args := range [][]string{{"purge", "--all", "--yes"}, {"remove", "--purge", "--yes", "proj"}} {
		if code := h.run(args...); code != 2 || !strings.Contains(h.stderr.String(), "in use by a running monitor") {
			t.Errorf("%v while locked: exit %d: %s", args, code, h.stderr.String())
		}
	}
	l.Release()
	if code := h.run("purge", "--all"); code != 0 || !strings.Contains(h.stdout.String(), "dry run") {
		t.Errorf("purge after release: exit %d: %s", code, h.stderr.String())
	}
}

func TestFlagErrors(t *testing.T) {
	h := newHarness(t)
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"--interval", "2s"}, "--interval applies to live paths only"},
		{[]string{"--scenario", "journey", "--interval", "2s"}, "--interval applies to live paths only"},
		{[]string{"--scenario", "journey", "somepath"}, "--scenario applies to the fixture scenario only"},
		{[]string{"--interval", "0s", "somepath"}, "--interval must be > 0"},
		{[]string{"--speed", "-1"}, "--speed must be ≥ 0"},
		{[]string{"--clock", "bad"}, "--clock:"},
		{[]string{"--scenario", "nope"}, "nope"},
		{[]string{"--scenario", "journey", "list"}, "--scenario does not apply to list"},
		{[]string{"--bogus"}, "flag provided but not defined"},
		{[]string{"add"}, "usage: repolens add"},
	}
	for _, c := range cases {
		if code := h.run(c.args...); code != 2 || !strings.Contains(h.stderr.String(), c.want) {
			t.Errorf("%v: exit %d, stderr %q; want 2 and %q", c.args, code, h.stderr.String(), c.want)
		}
	}
	if code := h.run("-h"); code != 0 {
		t.Errorf("-h exit %d", code)
	}
	if len(h.fixtures)+len(h.lives) != 0 {
		t.Error("a UI started on a flag error")
	}
}

func TestDataDirResolution(t *testing.T) {
	c := cli{env: func(k string) string {
		return map[string]string{"HOME": "/h", "XDG_DATA_HOME": "relative"}[k]
	}}
	if got, _ := c.dbPath(""); got != "/h/.local/share/repolens/repolens.db" {
		t.Errorf("relative XDG_DATA_HOME: %s, want HOME fallback", got)
	}
	c.env = func(string) string { return "" }
	if _, err := c.dbPath(""); err == nil {
		t.Error("no HOME: want error")
	}
}

type retireRecorder struct {
	gitsrc.Journal
	retired []string
}

func (r *retireRecorder) Retire(_ context.Context, id string) error {
	r.retired = append(r.retired, id)
	return nil
}

// Startup retires a restored generation only when its checkout is gone, not
// when the checkout is monitored under another ID (failed enrollment).
func TestRestoredStateRetiresByPath(t *testing.T) {
	loaded := store.Loaded{Updates: []model.Update{
		{Worktree: model.Worktree{ID: "p@/w", Project: "p", Path: "/w"}},
		{Worktree: model.Worktree{ID: "p@/gone", Project: "p", Path: "/gone"}},
	}}
	live := []model.Update{{Worktree: model.Worktree{ID: "p@/w\x00unsaved", Project: "p", Path: "/w"}}}
	j := &retireRecorder{}
	restoredState(context.Background(), loaded, live, j)
	if len(j.retired) != 1 || j.retired[0] != "p@/gone" {
		t.Fatalf("retired %q, want only p@/gone", j.retired)
	}
}

func TestSameOrBelowByIdentity(t *testing.T) {
	root := t.TempDir()
	data := filepath.Join(root, "sub", "data")
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	if !sameOrBelow(filepath.Join(data, "not-yet"), root) || !sameOrBelow(root, root) {
		t.Error("data dir inside the checkout not detected")
	}
	if sameOrBelow(t.TempDir(), root) {
		t.Error("unrelated dir reported inside")
	}
}

func TestVersion(t *testing.T) {
	old := version
	version = "v9.8.7"
	t.Cleanup(func() { version = old })
	for _, args := range [][]string{{"--version"}, {"-version"}, {"version"}} {
		h := newHarness(t)
		if code := h.run(args...); code != 0 || h.stdout.String() != "repolens v9.8.7\n" || h.stderr.Len() != 0 {
			t.Errorf("%v: code %d stdout %q stderr %q", args, code, h.stdout.String(), h.stderr.String())
		}
		if len(h.fixtures)+len(h.lives) != 0 {
			t.Errorf("%v started a session", args)
		}
	}
	for _, args := range [][]string{{"--version", "."}, {"--version", "--speed", "0"}, {"version", "x"}} {
		h := newHarness(t)
		if code := h.run(args...); code != 2 {
			t.Errorf("%v: code %d, want 2", args, code)
		}
	}
}
