package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestRootsResolveAliases: a root named through a symlink (on either side)
// or another case still matches, and the path comes back spelled under
// the registered root (security review round 2 #6).
func TestRootsResolveAliases(t *testing.T) {
	tmp := t.TempDir()
	real := filepath.Join(tmp, "real", "repo")
	if err := os.MkdirAll(filepath.Join(real, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(tmp, "alias")
	if err := os.Symlink(filepath.Join(tmp, "real"), alias); err != nil {
		t.Skip("no symlinks:", err)
	}
	for _, tc := range []struct {
		name, root, in, want string
	}{
		{"alias in event", real, filepath.Join(alias, "repo", "sub", "f.go"), filepath.Join(real, "sub", "f.go")},
		{"alias cwd", real, filepath.Join(alias, "repo") + string(filepath.Separator), real},
		{"deleted file under alias", real, filepath.Join(alias, "repo", "gone", "x.go"), filepath.Join(real, "gone", "x.go")},
		{"alias registered", filepath.Join(alias, "repo"), filepath.Join(real, "sub"), filepath.Join(alias, "repo", "sub")},
		{"lexical", real, filepath.Join(real, "a.go"), filepath.Join(real, "a.go")},
	} {
		root, got, ok := Roots{{Path: tc.root}}.Resolve(tc.in)
		if !ok || got != tc.want || root.Path != filepath.Clean(tc.root) {
			t.Errorf("%s: Resolve(%q) = %q, %q, %v; want %q", tc.name, tc.in, root.Path, got, ok, tc.want)
		}
	}
	for _, out := range []string{filepath.Join(tmp, "real"), filepath.Join(alias, "repository"), filepath.Join(tmp, "elsewhere", "x")} {
		if _, got, ok := (Roots{{Path: real}}).Resolve(out); ok {
			t.Errorf("Resolve(%q) = %q, want outside", out, got)
		}
	}

	// A case-insensitive file system: the same directory by identity.
	upper := filepath.Join(tmp, "real", "REPO")
	if _, err := os.Stat(upper); err != nil {
		t.Logf("case-sensitive file system: case alias not tested")
		return
	}
	if _, got, ok := (Roots{{Path: real}}).Resolve(filepath.Join(upper, "sub")); !ok || !strings.EqualFold(got, filepath.Join(real, "sub")) {
		t.Errorf("case alias: %q, %v", got, ok)
	}
}

// TestRootsResolveSymlinkOut: a path lexically inside a root that resolves
// (through a symlink in the checkout) outside every root is not in the
// root; one resolving into another root belongs to that root.
func TestRootsResolveSymlinkOut(t *testing.T) {
	tmp := t.TempDir()
	repo, other, outside := filepath.Join(tmp, "repo"), filepath.Join(tmp, "other"), filepath.Join(tmp, "outside")
	for _, d := range []string{repo, other, outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(repo, "out")); err != nil {
		t.Skip("no symlinks:", err)
	}
	if err := os.Symlink(other, filepath.Join(repo, "to-other")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "secret"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	roots := Roots{{Path: repo}, {Path: other}}
	for _, p := range []string{filepath.Join(repo, "out", "secret"), filepath.Join(repo, "out", "new.txt"), filepath.Join(repo, "out")} {
		if root, got, ok := roots.Resolve(p); ok {
			t.Errorf("Resolve(%q) = %q in %q, want outside", p, got, root.Path)
		}
	}
	root, got, ok := roots.Resolve(filepath.Join(repo, "to-other", "a.go"))
	if !ok || root.Path != other || got != filepath.Join(other, "a.go") {
		t.Errorf("into other root: %q, %q, %v", root.Path, got, ok)
	}
	if _, got, ok := roots.Resolve(filepath.Join(repo, "a.go")); !ok || got != filepath.Join(repo, "a.go") {
		t.Errorf("plain path: %q, %v", got, ok)
	}
}

// TestWriteRootsKeepsLivePID: a live entry keeps its monitor pid through
// the dedup, also when the same path is registered.
func TestWriteRootsKeepsLivePID(t *testing.T) {
	file := filepath.Join(t.TempDir(), RootsFile)
	if err := WriteRoots(file, Roots{{Path: "/w/a", AgentText: true}, {Path: "/w/a", LivePID: 7}, {Path: "/w/b", LivePID: 9}}); err != nil {
		t.Fatal(err)
	}
	got, err := LoadRoots(file)
	if err != nil {
		t.Fatal(err)
	}
	want := Roots{{Path: "/w/a", AgentText: true, LivePID: 7}, {Path: "/w/b", LivePID: 9}}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("roots %+v, want %+v", got, want)
	}
}

// TestCanonicalLinkBudget: canonical resolves links in one forward walk
// and gives up past maxLinks (a loop), like the kernel's ELOOP.
func TestCanonicalLinkBudget(t *testing.T) {
	root := t.TempDir()
	if err := os.Symlink(".", filepath.Join(root, "l")); err != nil {
		t.Skip("no symlinks:", err)
	}
	real, _ := filepath.EvalSymlinks(root)
	links := func(n int) string { return filepath.Join(root, strings.Repeat("l/", n)) }
	if got, ok := canonical(links(5) + "/gone/x"); !ok || got != filepath.Join(real, "gone", "x") {
		t.Errorf("5 links: %q, %v", got, ok)
	}
	if got, ok := canonical(links(maxLinks)); !ok || got != real {
		t.Errorf("%d links: %q, %v", maxLinks, got, ok)
	}
	if got, ok := canonical(links(maxLinks + 1)); ok {
		t.Errorf("%d links resolved to %q", maxLinks+1, got)
	}
	if _, _, ok := (Roots{{Path: root}}).Resolve(links(maxLinks + 1)); ok {
		t.Error("a path past the link budget resolved into the root")
	}
	if got, ok := canonical(filepath.Join(root, "a", "..", "b")); !ok || got != filepath.Join(real, "b") {
		t.Errorf("dotdot: %q", got)
	}
}
