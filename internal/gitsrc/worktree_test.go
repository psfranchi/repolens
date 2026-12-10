package gitsrc

import (
	"reflect"
	"testing"
)

func TestParseWorktrees(t *testing.T) {
	main := WorktreeEntry{Path: "/src/m", HEAD: initOID, Branch: "main"}
	feat := WorktreeEntry{Path: "/src/m-feat", HEAD: initOID, Branch: "feat"}
	det := WorktreeEntry{Path: "/src/m-det", HEAD: initOID, Detached: true}
	tests := []struct {
		file string
		want []WorktreeEntry
	}{
		{"worktree_main_linked.z", []WorktreeEntry{main, feat}},
		{"worktree_detached.z", []WorktreeEntry{main, det, feat}},
		{"worktree_locked_prunable.z", []WorktreeEntry{main, det, feat,
			{Path: "/src/m-lk", HEAD: initOID, Branch: "lk", Locked: true},
			{Path: "/src/m-pr", HEAD: initOID, Branch: "pr", Prunable: true}}},
		{"worktree_bare.z", []WorktreeEntry{{Path: "/src/bare.git", Bare: true},
			{Path: "/src/bare-wt", HEAD: initOID, Branch: "main"}}},
		{"worktree_unborn.z", []WorktreeEntry{{Path: "/src/eu", Branch: "main"}}},
	}
	for _, tc := range tests {
		t.Run(tc.file, func(t *testing.T) {
			got, err := ParseWorktrees(readTestdata(t, tc.file))
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got  %+v\nwant %+v", got, tc.want)
			}
		})
	}
}

func TestParseWorktreesRejectsBadInput(t *testing.T) {
	full := readTestdata(t, "worktree_main_linked.z")
	for name, in := range map[string][]byte{
		"truncated":      full[:len(full)-1],
		"cut mid record": full[:20],
		"attr outside":   []byte("HEAD x\x00\x00"),
		"unterminated":   []byte("worktree /a\x00worktree /b\x00\x00"),
		"leading empty":  []byte("\x00\x00"),
	} {
		if _, err := ParseWorktrees(in); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}
