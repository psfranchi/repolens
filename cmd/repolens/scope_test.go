package main

import (
	"reflect"
	"testing"

	"github.com/psfranchi/repolens/internal/agent"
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
