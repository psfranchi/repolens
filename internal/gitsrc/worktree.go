package gitsrc

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
)

// WorktreeEntry is one record of `git worktree list --porcelain -z`.
type WorktreeEntry struct {
	Path     string
	HEAD     string // empty when unborn or bare
	Branch   string // without refs/heads/
	Detached bool
	Bare     bool
	Locked   bool
	Prunable bool
}

// ParseWorktrees parses `git worktree list --porcelain -z`: NUL-terminated
// attributes, each record ended by an empty attribute.
func ParseWorktrees(out []byte) ([]WorktreeEntry, error) {
	if len(out) == 0 {
		return nil, nil
	}
	if !bytes.HasSuffix(out, []byte{0, 0}) {
		return nil, errors.New("worktree list: truncated output")
	}
	var list []WorktreeEntry
	var cur *WorktreeEntry
	for _, attr := range strings.Split(string(out[:len(out)-1]), "\x00") {
		if attr == "" {
			if cur == nil {
				return nil, errors.New("worktree list: empty record")
			}
			list = append(list, *cur)
			cur = nil
			continue
		}
		key, val, _ := strings.Cut(attr, " ")
		if key == "worktree" {
			if cur != nil {
				return nil, fmt.Errorf("worktree list: record for %q not terminated", cur.Path)
			}
			cur = &WorktreeEntry{Path: val}
			continue
		}
		if cur == nil {
			return nil, fmt.Errorf("worktree list: %q outside a record", attr)
		}
		switch key {
		case "HEAD":
			if strings.Trim(val, "0") != "" {
				cur.HEAD = val
			}
		case "branch":
			cur.Branch = strings.TrimPrefix(val, "refs/heads/")
		case "detached":
			cur.Detached = true
		case "bare":
			cur.Bare = true
		case "locked":
			cur.Locked = true
		case "prunable":
			cur.Prunable = true
		}
	}
	if cur != nil {
		return nil, errors.New("worktree list: truncated output")
	}
	return list, nil
}
