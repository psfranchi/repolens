package gitsrc

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"testing"

	"github.com/psfranchi/repolens/internal/model"
)

// headActs returns the activities the last poll added, oldest first, as
// "type kind summary".
func (m *manual) step(t *testing.T) []string {
	t.Helper()
	before := len(m.st.Activities)
	m.poll(t)
	var out []string
	for _, a := range m.st.Activities[before:] {
		out = append(out, strings.TrimSpace(fmt.Sprintf("%s %s %s", a.Type, a.HeadKind, a.Summary)))
	}
	return out
}

func shortHead(t *testing.T, dir string) string {
	return strings.TrimSpace(gitT(t, dir, "rev-parse", "--short=7", "HEAD"))
}

func commitEmpty(t *testing.T, dir, msg string) {
	gitT(t, dir, "commit", "-q", "--allow-empty", "-m", msg)
}

func TestHeadMoves(t *testing.T) {
	liveEnv(t)
	dir := committedRepo(t, map[string]string{"a.txt": "a\n"})
	m := newManual(t, dir)

	commitEmpty(t, dir, "one")
	commitEmpty(t, dir, "two")
	if got := m.step(t); strings.Join(got, "|") != "commit  one|commit  two" {
		t.Fatalf("two commits: %q", got)
	}

	gitT(t, dir, "commit", "-q", "--amend", "--allow-empty", "-m", "two again")
	if got := m.step(t); len(got) != 1 || !strings.HasPrefix(got[0], "commit amend two again (amends ") {
		t.Fatalf("amend: %q", got)
	}

	gitT(t, dir, "reset", "-q", "--hard", "HEAD~2")
	if got := m.step(t); strings.Join(got, "|") != "head reset reset back 2 commits to "+shortHead(t, dir) {
		t.Fatalf("reset: %q", got)
	}

	// Rebase-like: two commits replaced by three others on the same base.
	commitEmpty(t, dir, "x1")
	commitEmpty(t, dir, "x2")
	m.step(t)
	gitT(t, dir, "reset", "-q", "--hard", "HEAD~2")
	for _, s := range []string{"y1", "y2", "y3"} {
		commitEmpty(t, dir, s)
	}
	got := m.step(t)
	want := "head rewrite main rewritten: 2 commits replaced (reset/rebase/amend)|commit rewrite y1|commit rewrite y2|commit rewrite y3"
	if strings.Join(got, "|") != want {
		t.Fatalf("rewrite: %q", got)
	}

	gitT(t, dir, "checkout", "-q", "-b", "feat")
	if got := m.step(t); strings.Join(got, "|") != "head switch switched to feat at "+shortHead(t, dir) {
		t.Fatalf("switch: %q", got)
	}
	gitT(t, dir, "checkout", "-q", "--detach")
	if got := m.step(t); strings.Join(got, "|") != "head switch detached HEAD at "+shortHead(t, dir) {
		t.Fatalf("detach: %q", got)
	}
}

func TestHeadMoveCapsEnumeration(t *testing.T) {
	liveEnv(t)
	dir := committedRepo(t, map[string]string{"a.txt": "a\n"})
	m := newManual(t, dir)
	// 205 commits in one fast-import stream.
	var in strings.Builder
	parent := strings.TrimSpace(gitT(t, dir, "rev-parse", "HEAD"))
	for i := 1; i <= 205; i++ {
		msg := fmt.Sprintf("c%d", i)
		fmt.Fprintf(&in, "commit refs/heads/main\ncommitter T <t@example.invalid> %d +0000\ndata %d\n%s\n", 1700000000+i, len(msg), msg)
		if i == 1 {
			fmt.Fprintf(&in, "from %s\n", parent)
		}
		fmt.Fprintf(&in, "M 644 inline f%d.txt\ndata 2\n%d\n\n", i%3, i%10)
	}
	cmd := exec.Command("git", "-C", dir, "fast-import", "--quiet")
	cmd.Stdin = strings.NewReader(in.String())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("fast-import: %v\n%s", err, out)
	}
	gitT(t, dir, "reset", "-q", "--hard")
	got := m.step(t)
	if len(got) != maxEnumerated || got[0] != "commit  c6 (+5 earlier commits not listed)" || got[len(got)-1] != "commit  c205" {
		t.Fatalf("%d activities, first %q last %q", len(got), got[0], got[len(got)-1])
	}
}

func TestUnbornToFirstCommit(t *testing.T) {
	liveEnv(t)
	dir := t.TempDir()
	gitT(t, dir, "init", "-q")
	write(t, dir, "a.txt", "a\n")
	m := newManual(t, dir)
	gitT(t, dir, "add", "a.txt")
	m.poll(t)
	gitT(t, dir, "commit", "-qm", "first")
	if got := m.step(t); strings.Join(got, "|") != "commit  first" {
		t.Fatalf("first commit: %q", got)
	}
	if v, _ := m.st.LatestVersion(m.id, "a.txt"); v.State != model.Committed || v.CommitSHA != shortHead(t, dir) {
		t.Fatalf("a.txt = %+v", v)
	}
}

// One commit replaced by a merge on the same base is a rewrite, not an
// amend: the amend test compares parent lists, not first-parent counts.
func TestMergeReplacingCommitIsNotAmend(t *testing.T) {
	liveEnv(t)
	dir := committedRepo(t, map[string]string{"a.txt": "a\n"})
	base := strings.TrimSpace(gitT(t, dir, "rev-parse", "HEAD"))
	gitT(t, dir, "checkout", "-q", "-b", "side")
	commitEmpty(t, dir, "side")
	gitT(t, dir, "checkout", "-q", "main")
	commitEmpty(t, dir, "c1")
	m := newManual(t, dir)
	gitT(t, dir, "reset", "-q", "--hard", base)
	gitT(t, dir, "merge", "-q", "--no-ff", "-m", "merge side", "side")
	got := m.step(t)
	if len(got) == 0 || !strings.HasPrefix(got[0], "head rewrite ") {
		t.Fatalf("merge replacing c1: %q", got)
	}
}

// A git failure that is not a missing object (here: cancelled) fails the
// poll instead of being taken for a history rewrite.
func TestHeadInfoTransientErrorIsNotRewrite(t *testing.T) {
	liveEnv(t)
	dir := committedRepo(t, map[string]string{"a.txt": "a\n"})
	prev := strings.TrimSpace(gitT(t, dir, "rev-parse", "HEAD"))
	commitEmpty(t, dir, "next")
	cur := strings.TrimSpace(gitT(t, dir, "rev-parse", "HEAD"))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	h, err := headInfo(ctx, dir, nil, cur, Snapshot{OID: prev})
	if err == nil {
		t.Fatalf("cancelled headInfo = %+v, want an error", h)
	}
	// A previous HEAD that no longer exists still reads as a rewrite.
	h, err = headInfo(context.Background(), dir, nil, cur, Snapshot{OID: strings.Repeat("1", 40)})
	if err != nil || h.Kind != model.HeadRewrite {
		t.Fatalf("missing previous HEAD = %+v, %v", h, err)
	}
}

// A known HEAD git no longer has (gc'd) does not fail the backfill.
func TestBackfillIgnoresMissingKnownHead(t *testing.T) {
	liveEnv(t)
	dir := committedRepo(t, map[string]string{"a.txt": "a\n"})
	commitEmpty(t, dir, "two")
	cs, err := backfill(context.Background(), dir, nil, 5, []string{strings.Repeat("1", 40)})
	if err != nil || len(cs) != 2 {
		t.Fatalf("backfill = %d commits, %v", len(cs), err)
	}
	base := strings.TrimSpace(gitT(t, dir, "rev-parse", "HEAD~1"))
	if cs, err = backfill(context.Background(), dir, nil, 5, []string{base}); err != nil || len(cs) != 1 || cs[0].Subject != "two" {
		t.Fatalf("backfill past a known HEAD = %+v, %v", cs, err)
	}
}
