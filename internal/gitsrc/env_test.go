package gitsrc

import (
	"path/filepath"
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
