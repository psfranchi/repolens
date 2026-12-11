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
