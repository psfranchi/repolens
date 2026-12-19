package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/psfranchi/repolens/internal/agent"
	"github.com/psfranchi/repolens/internal/model"
)

// A shell command's directories are scoped like reported paths: kept inside
// a monitored checkout, dropped elsewhere. A worktree it creates is kept
// when git ran in a monitored checkout (it becomes one of its worktrees),
// even before it is listed.
func TestScopeEventDirs(t *testing.T) {
	roots := agent.Roots{{Path: "/w/repo"}, {Path: "/w/repo.old"}}
	ev := agent.Event{Cwd: "/w/repo",
		Dirs: []string{"/w/repo.old/sub", "/etc", "/w/repo.feat"},
		NewWorktrees: []agent.WorktreeAdd{{Path: "/w/repo.feat", From: "/w/repo"},
			{Path: "/tmp/x", From: "/tmp/other"}, {Path: "/w/repo.old", From: "/tmp/other"}}}
	scopeEvent(roots, &ev)
	if !reflect.DeepEqual(ev.Dirs, []string{"/w/repo.old/sub"}) {
		t.Errorf("dirs %q", ev.Dirs)
	}
	want := []agent.WorktreeAdd{{Path: "/w/repo.feat", From: "/w/repo"}, {Path: "/w/repo.old"}}
	if !reflect.DeepEqual(ev.NewWorktrees, want) {
		t.Errorf("worktrees %+v, want %+v", ev.NewWorktrees, want)
	}
}

// loopCommand is a ~4 KB shell command that cds through a `l -> .` link
// loop again and again, then force-pushes (security review v0.1.2 #1).
func loopCommand(n int) string {
	deep := strings.Repeat("l/", n)
	var b strings.Builder
	for b.Len() < 4096-len(deep)-24 {
		b.WriteString("cd " + deep + ";cd ..;")
	}
	b.WriteString("git push -f")
	return b.String()
}

// TestScopeSymlinkLoopBounded: a command cd-ing through a symlink loop is
// scoped in well under the hook timeout, and its event is still spooled
// with its git operation (security review v0.1.2 #1).
func TestScopeSymlinkLoopBounded(t *testing.T) {
	h := newHarness(t)
	root := t.TempDir()
	if err := os.Symlink(".", filepath.Join(root, "l")); err != nil {
		t.Skip("no symlinks:", err)
	}
	h.writeRoots(agent.Roots{{Path: root}})
	limit := 50 * time.Millisecond
	if raceEnabled {
		limit *= 5
	}
	for _, n := range []int{20, 39, 41, 120, 240} {
		cmd := loopCommand(n)
		dirs, adds := agent.ShellDirs(cmd, root)
		ev := agent.Event{Cwd: root, Dirs: dirs, NewWorktrees: adds}
		start := time.Now()
		scopeEvent(agent.Roots{{Path: root}}, &ev)
		if took := time.Since(start); took > limit {
			t.Errorf("n=%d: scoping %d dirs took %v, want < %v", n, len(dirs), took, limit)
		}
	}
	b, _ := json.Marshal(map[string]any{
		"session_id": "s1", "cwd": root, "hook_event_name": "PostToolUse", "prompt_id": "p1",
		"tool_name": "Bash", "tool_use_id": "u1", "tool_input": map[string]any{"command": loopCommand(240)},
	})
	h.stdin = string(b)
	start := time.Now()
	h.run("ingest", "--client", "claude")
	t.Logf("ingest of the loop command: %v", time.Since(start))
	recs := h.spooled()
	if len(recs) != 1 || recs[0].Event.GitOp != (model.GitOp{Verb: "push", Class: model.GitRewrite}) {
		t.Fatalf("spooled %+v, want the push event", recs)
	}
}

// TestScopeBudgetKeepsEvent: past the scoping budget the remaining paths
// and directories are dropped, never the event.
func TestScopeBudgetKeepsEvent(t *testing.T) {
	defer func(b time.Duration) { scopeBudget = b }(scopeBudget)
	scopeBudget = 0
	ev := agent.Event{Cwd: "/w/repo", Dirs: []string{"/w/repo/a"},
		NewWorktrees: []agent.WorktreeAdd{{Path: "/w/repo.b", From: "/w/repo"}},
		Paths:        []agent.PathChange{{Op: agent.OpUpdate, Path: "/w/repo/x.go"}},
		GitOp:        model.GitOp{Verb: "push", Class: model.GitRewrite}}
	if n := scopeEvent(agent.Roots{{Path: "/w/repo"}}, &ev); n != 1 {
		t.Errorf("dropped %d paths, want 1", n)
	}
	if ev.Cwd != "/w/repo" || ev.Dirs != nil || ev.NewWorktrees != nil || ev.Paths != nil || ev.GitOp.Verb != "push" {
		t.Errorf("event %+v", ev)
	}
}

// TestScopeDirBounds: directories too deep or too long are dropped before
// they are resolved.
func TestScopeDirBounds(t *testing.T) {
	deep := "/w/repo/" + strings.Repeat("d/", 70)
	long := "/w/repo/" + strings.Repeat("x", 1100)
	ev := agent.Event{Cwd: "/w/repo", Dirs: []string{deep, long, "/w/repo/ok"},
		NewWorktrees: []agent.WorktreeAdd{{Path: deep, From: "/w/repo"}}}
	scopeEvent(agent.Roots{{Path: "/w/repo"}}, &ev)
	if !reflect.DeepEqual(ev.Dirs, []string{"/w/repo/ok"}) || ev.NewWorktrees != nil {
		t.Errorf("dirs %q, worktrees %+v", ev.Dirs, ev.NewWorktrees)
	}
}

// BenchmarkScopeLoop: scoping the symlink-loop command of
// TestScopeSymlinkLoopBounded, and an ordinary one.
func BenchmarkScopeLoop(b *testing.B) {
	root := b.TempDir()
	if err := os.Symlink(".", filepath.Join(root, "l")); err != nil {
		b.Skip("no symlinks:", err)
	}
	roots := agent.Roots{{Path: root}}
	for name, cmd := range map[string]string{"loop": loopCommand(240), "ordinary": "cd l && git -C .. status && git worktree add ../wt"} {
		dirs, adds := agent.ShellDirs(cmd, root)
		b.Run(name, func(b *testing.B) {
			for b.Loop() {
				ev := agent.Event{Cwd: root, Dirs: slices.Clone(dirs), NewWorktrees: slices.Clone(adds)}
				scopeEvent(roots, &ev)
			}
		})
	}
}
