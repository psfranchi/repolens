package main

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/psfranchi/repolens/internal/agent"
	"github.com/psfranchi/repolens/internal/store"
)

// writeRoots rewrites <data dir>/roots.json, the checkouts whose agent
// events `repolens ingest` keeps: every registered repository's checkouts
// plus extra (the checkouts a monitor is watching now). A failure only
// warns: ingest then drops events (missing roots.json) or uses the last
// written list.
func (c cli) writeRoots(ctx context.Context, s *store.Store, extra []string) {
	if err := writeRootsFile(ctx, s, extra); err != nil {
		fmt.Fprintln(c.stderr, "repolens: agent roots:", err)
	}
}

func writeRootsFile(ctx context.Context, s *store.Store, extra []string) error {
	registered, err := s.AgentRoots(ctx)
	if err != nil {
		return err
	}
	roots := make(agent.Roots, 0, len(registered)+len(extra))
	text := map[string]bool{}
	for _, r := range registered {
		roots = append(roots, agent.Root{Path: r.Path, AgentText: r.AgentText})
		text[r.Path] = r.AgentText
	}
	for _, p := range extra {
		roots = append(roots, agent.Root{Path: p, AgentText: text[p]})
	}
	return agent.WriteRoots(filepath.Join(filepath.Dir(s.Path()), agent.RootsFile), roots)
}
