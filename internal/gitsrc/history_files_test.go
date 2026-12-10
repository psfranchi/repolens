package gitsrc

import (
	"context"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// changedFiles keeps both sides of a rename (a dirty rename source that
// leaves status was committed, not resolved) and takes paths literally,
// whatever bytes they start with.
func TestChangedFilesRenamesAndOddNames(t *testing.T) {
	liveEnv(t)
	dir := committedRepo(t, map[string]string{"a.txt": "a\na\na\na\n"})
	gitT(t, dir, "mv", "a.txt", "b.txt")
	write(t, dir, "\nnl", "x\n")
	write(t, dir, "\x01hdr", "y\n")
	gitT(t, dir, "add", ".")
	gitT(t, dir, "commit", "-qm", "rename")
	gitT(t, dir, "commit", "-q", "--allow-empty", "-m", "empty")
	head := strings.TrimSpace(gitT(t, dir, "rev-parse", "HEAD~1"))
	files, err := changedFiles(context.Background(), dir, nil, []string{"HEAD~2..HEAD"}, 10, true)
	if err != nil {
		t.Fatal(err)
	}
	got := append([]string{}, files[head]...)
	sort.Strings(got)
	want := []string{"\x01hdr", "\nnl", "a.txt", "b.txt"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("files = %q, want %q (all: %q)", got, want, files)
	}
}
