package gitsrc

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestInheritedGitEnvIgnored: git variables in RepoLens's own environment
// (as when it is started from a git hook or an agent's shell) must not
// redirect a scan to another repository nor inject config.
func TestInheritedGitEnvIgnored(t *testing.T) {
	liveEnv(t)
	dir := committedRepo(t, map[string]string{"a.txt": "a\n"})
	other := committedRepo(t, map[string]string{"b.txt": "b\n"})
	write(t, dir, "a.txt", "a2\n")
	write(t, dir, "u.txt", "u\n")
	write(t, other, "b.txt", "b2\n")
	t.Setenv("GIT_DIR", filepath.Join(other, ".git"))
	t.Setenv("GIT_WORK_TREE", other)
	t.Setenv("GIT_INDEX_FILE", filepath.Join(other, ".git", "index"))
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "status.showUntrackedFiles")
	t.Setenv("GIT_CONFIG_VALUE_0", "no")
	m := newManual(t, dir)
	w, _ := m.st.Worktree(m.id)
	var got []string
	for _, f := range w.Status {
		got = append(got, f.Path)
	}
	if strings.Join(got, "|") != "a.txt|u.txt" || w.Err != "" {
		t.Fatalf("scan of %s saw %v (err %q)", dir, got, w.Err)
	}
	for _, kv := range gitEnv() {
		k, _, _ := strings.Cut(kv, "=")
		if k == "GIT_DIR" || k == "GIT_WORK_TREE" || k == "GIT_INDEX_FILE" || k == "GIT_CONFIG_COUNT" ||
			strings.HasPrefix(k, "GIT_CONFIG_KEY_") || strings.HasPrefix(k, "GIT_CONFIG_VALUE_") {
			t.Errorf("gitEnv kept %s", kv)
		}
		if k == "GIT_CONFIG_GLOBAL" && kv != "GIT_CONFIG_GLOBAL=/dev/null" {
			t.Errorf("gitEnv changed %s", kv)
		}
	}
}

// TestNoLazyFetch: reading a missing object of a partial clone must not
// fetch it from the promisor remote, even when the remote is reachable and
// RepoLens's own environment asks for lazy fetching.
func TestNoLazyFetch(t *testing.T) {
	liveEnv(t)
	src := committedRepo(t, map[string]string{"a.txt": "secret blob\n"})
	gitT(t, src, "config", "uploadpack.allowFilter", "true")
	blob := strings.TrimSpace(gitT(t, src, "rev-parse", "HEAD:a.txt"))
	clone := filepath.Join(t.TempDir(), "clone")
	gitT(t, filepath.Dir(clone), "clone", "-q", "--no-checkout", "--filter=blob:none", "file://"+src, clone)
	t.Setenv("GIT_NO_LAZY_FETCH", "0")
	out, _, err := runGit(context.Background(), gitCall{dir: clone, limit: 1 << 10}, "cat-file", "-p", blob)
	if err == nil {
		t.Fatalf("missing blob was fetched: %q", out)
	}
	if !slices.Contains(callEnv(nil), "GIT_NO_LAZY_FETCH=1") {
		t.Fatalf("callEnv lacks GIT_NO_LAZY_FETCH=1")
	}
	for _, kv := range callEnv(nil) {
		if kv == "GIT_NO_LAZY_FETCH=0" {
			t.Fatalf("callEnv kept inherited %s", kv)
		}
	}
	// Control: plain git does fetch it, so the clone really is partial.
	if got := gitT(t, clone, "cat-file", "-p", blob); got != "secret blob\n" {
		t.Fatalf("control fetch got %q", got)
	}
}
