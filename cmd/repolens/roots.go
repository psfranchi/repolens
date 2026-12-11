package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/psfranchi/repolens/internal/agent"
	"github.com/psfranchi/repolens/internal/store"
)

// writeRoots rewrites <data dir>/roots.json, the checkouts whose agent
// events `repolens ingest` keeps: every registered repository's checkouts,
// the live checkouts of running monitors, plus extra (the checkouts this
// monitor is watching now). A failure only warns: ingest then drops events
// (missing roots.json) or uses the last written list.
func (c cli) writeRoots(ctx context.Context, s *store.Store, extra []string) {
	if err := writeRootsFile(ctx, s, extra); err != nil {
		fmt.Fprintln(c.stderr, "repolens: agent roots:", err)
	}
}

// writeRootsFile writes the registry's roots and extra, tagged as this
// process's live roots. A nil extra (a registry command: add, remove,
// agent-text) keeps every live entry whose monitor still runs; a monitor
// (extra not nil) replaces its own and keeps other running monitors'.
// Agent text of a live entry follows the registry.
func writeRootsFile(ctx context.Context, s *store.Store, extra []string) error {
	registered, err := s.AgentRoots(ctx)
	if err != nil {
		return err
	}
	file := filepath.Join(filepath.Dir(s.Path()), agent.RootsFile)
	roots := make(agent.Roots, 0, len(registered)+len(extra))
	text := map[string]bool{}
	for _, r := range registered {
		roots = append(roots, agent.Root{Path: r.Path, AgentText: r.AgentText})
		text[filepath.Clean(r.Path)] = r.AgentText
	}
	self := 0
	if extra != nil {
		self = os.Getpid()
	}
	for _, p := range extra {
		roots = append(roots, agent.Root{Path: p, AgentText: text[filepath.Clean(p)], LivePID: self})
	}
	if old, err := agent.LoadRoots(file); err == nil {
		for _, r := range old {
			if r.LivePID != 0 && r.LivePID != self && processAlive(r.LivePID) {
				roots = append(roots, agent.Root{Path: r.Path, AgentText: text[filepath.Clean(r.Path)], LivePID: r.LivePID})
			}
		}
	}
	return agent.WriteRoots(file, roots)
}
