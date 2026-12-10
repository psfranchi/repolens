package gitsrc

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// TestFrozenDiffIgnoresRepoConfig: the temp dir may sit inside a
// repository (TMPDIR in a checkout); its config must not apply.
func TestFrozenDiffIgnoresRepoConfig(t *testing.T) {
	liveEnv(t)
	repo := t.TempDir()
	gitT(t, repo, "init", "-q")
	gitT(t, repo, "config", "diff.context", "0")
	tmp := filepath.Join(repo, "tmp")
	if err := os.Mkdir(tmp, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", tmp)
	d := frozenDiff(context.Background(), "", []byte("a\nb\nc\n"), []byte("a\nB\nc\n"))
	if got := hunkText(d); got != " a\n-b\n+B\n c\n" {
		t.Fatalf("diff = %q (%+v)", got, d)
	}
	if again := frozenDiff(context.Background(), "", []byte("a\nb\nc\n"), []byte("a\nB\nc\n")); hunkText(again) != hunkText(d) {
		t.Fatal("not deterministic")
	}
	if entries, _ := os.ReadDir(tmp); len(entries) != 0 {
		t.Fatalf("temp dir left behind: %v", entries)
	}
	if d := frozenDiff(context.Background(), "", []byte("x"), []byte("x\x00y")); d.Unavailable != "binary file" {
		t.Fatalf("binary = %+v", d)
	}
}

func TestSizeLabel(t *testing.T) {
	for n, want := range map[int64]string{1 << 20: "1 MB", 512 << 10: "512 KB", 1000: "1000 bytes"} {
		if got := sizeLabel(n); got != want {
			t.Errorf("sizeLabel(%d) = %q, want %q", n, got, want)
		}
	}
}
