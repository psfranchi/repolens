package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/psfranchi/repolens/internal/agent"
	"github.com/psfranchi/repolens/internal/store"
)

// A monitor's live checkouts (an unregistered `repolens <path>` and a
// worktree it enrolled) survive a roots.json rewrite by agent-text (and
// add / remove): an event queued for them keeps its paths, and a rename
// across them stays a rename (release review #3).
func TestLiveRootsSurviveRegistryRewrite(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	if err := os.MkdirAll(h.dataDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(h.defaultDB(), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpsertRepo(ctx, "/reg/.git", "reg", "/reg", true); err != nil {
		t.Fatal(err)
	}
	s.Close()
	// The monitor: `repolens /work/explicit`, then a new linked worktree.
	s, err = store.Open(h.defaultDB(), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := writeRootsFile(ctx, s, []string{"/work/explicit"}); err != nil {
		t.Fatal(err)
	}
	newRootsRefresher(s, []string{"/work/explicit"}, func(n string) { t.Error(n) }).enrolled("/work/explicit-wt")
	s.Close()

	patch := `*** Begin Patch\n*** Update File: /work/explicit/x.go\n*** Move to: /work/explicit-wt/x.go\n*** End Patch\n`
	h.stdin = `{"session_id": "s", "cwd": "/work/explicit-wt", "turn_id": "t1", "hook_event_name": "PostToolUse", "tool_name": "apply_patch", "tool_use_id": "c1", "tool_input": {"command": "` + patch + `"}, "tool_response": "Exit code: 0"}`
	if code := h.run("ingest", "--client", "codex"); code != 0 {
		t.Fatalf("ingest exit %d: %s", code, h.stderr.String())
	}
	if code := h.run("agent-text", "reg", "on"); code != 0 {
		t.Fatalf("agent-text exit %d: %s", code, h.stderr.String())
	}
	roots, err := agent.LoadRoots(filepath.Join(h.dataDir(), agent.RootsFile))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/work/explicit", "/work/explicit-wt"} {
		if root, ok := roots.Match(p); !ok || root.LivePID != os.Getpid() {
			t.Errorf("after agent-text, %s: %+v, %v (roots %+v)", p, root, ok, roots)
		}
	}
	if root, ok := roots.Match("/reg"); !ok || !root.AgentText {
		t.Errorf("registered root %+v, %v", root, ok)
	}

	fs := newFakeAgentStore()
	a := newAttributor(fs, agent.SpoolIn(h.dataDir()), func(any) {})
	a.now = time.Now
	a.roots = func() (agent.Roots, bool) {
		rs, err := agent.LoadRoots(filepath.Join(h.dataDir(), agent.RootsFile))
		return rs, err == nil
	}
	a.drain(ctx, true)
	if len(fs.ingested) != 1 {
		t.Fatalf("stored %d records", len(fs.ingested))
	}
	want := agent.PathChange{Path: "/work/explicit-wt/x.go", Op: agent.OpRename, From: "/work/explicit/x.go"}
	if got := fs.ingested[0].Event.Paths; len(got) != 1 || got[0] != want {
		t.Fatalf("paths %+v, want %+v", got, want)
	}
}

// A live entry whose monitor is gone is dropped at the next rewrite.
func TestDeadLiveRootsDropped(t *testing.T) {
	dir := t.TempDir()
	s, err := store.Open(filepath.Join(dir, "repolens.db"), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	file := filepath.Join(dir, agent.RootsFile)
	if err := agent.WriteRoots(file, agent.Roots{{Path: "/work/gone", LivePID: deadPID(t)}, {Path: "/work/here", LivePID: os.Getpid()}}); err != nil {
		t.Fatal(err)
	}
	if err := writeRootsFile(context.Background(), s, nil); err != nil {
		t.Fatal(err)
	}
	roots, _ := agent.LoadRoots(file)
	if _, ok := roots.Match("/work/gone"); ok {
		t.Errorf("dead monitor's root kept: %+v", roots)
	}
	if _, ok := roots.Match("/work/here"); !ok {
		t.Errorf("live monitor's root dropped: %+v", roots)
	}
}

// deadPID is the pid of a process that has exited.
func deadPID(t *testing.T) int {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	return cmd.Process.Pid
}
