package model

import (
	"fmt"
	"strings"
	"time"
)

// Save is one raw file-save observation before grouping.
type Save struct {
	Worktree string
	Path     string
	At       time.Time
	Source   Source
}

// GroupSaves merges consecutive saves of the same worktree and source into
// one Activity when each save follows the previous within gap. Input must be
// sorted by time. IDs are prefix-1, prefix-2, ...
func GroupSaves(saves []Save, gap time.Duration, prefix string) []Activity {
	var out []Activity
	for _, sv := range saves {
		if n := len(out); n > 0 {
			last := &out[n-1]
			if last.Worktree == sv.Worktree && last.Source == sv.Source && sv.At.Sub(last.End) <= gap {
				last.End = sv.At
				last.Saves = append(last.Saves, sv.At)
				if !contains(last.Files, sv.Path) {
					last.Files = append(last.Files, sv.Path)
				}
				continue
			}
		}
		out = append(out, Activity{
			ID:       fmt.Sprintf("%s-%d", prefix, len(out)+1),
			Worktree: sv.Worktree,
			Type:     ActivitySave,
			Source:   sv.Source,
			Start:    sv.At,
			End:      sv.At,
			Files:    []string{sv.Path},
			Saves:    []time.Time{sv.At},
		})
	}
	return out
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// ParseHunks parses unified-diff hunks: "@@" header lines followed by lines
// prefixed with ' ', '+' or '-'. Other lines are ignored.
func ParseHunks(text string) []Hunk {
	var hunks []Hunk
	for _, line := range strings.Split(strings.Trim(text, "\n"), "\n") {
		if strings.HasPrefix(line, "@@") {
			hunks = append(hunks, Hunk{Header: line})
			continue
		}
		if len(hunks) == 0 {
			continue
		}
		h := &hunks[len(hunks)-1]
		switch {
		case line == "": // editors strip the space of blank context lines
			h.Lines = append(h.Lines, DiffLine{Kind: ' '})
		case line[0] == ' ' || line[0] == '+' || line[0] == '-':
			h.Lines = append(h.Lines, DiffLine{Kind: line[0], Text: line[1:]})
		}
	}
	return hunks
}
