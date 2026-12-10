package gitsrc

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/psfranchi/repolens/internal/model"
)

const (
	initOID = "857bff7602d847c7c1ebc4a66d216c9eb9a0f637"
	blobA   = "de980441c3ab03a8c07dda1ad27b8a11f39deb1e"
	blobA2  = "d68dd4031d2ad5b7a3829ad7df6635e27a7daa22"
)

func readTestdata(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func fs(path string, x, y byte) model.FileStatus { return model.FileStatus{Path: path, X: x, Y: y} }

func untracked(path string) model.FileStatus {
	return model.FileStatus{Path: path, X: '?', Y: '?', Untracked: true}
}

func TestParseStatus(t *testing.T) {
	onMain := func(files ...model.FileStatus) Snapshot {
		return Snapshot{OID: initOID, Branch: "main", Files: files}
	}
	renamed := fs("renamed.txt", 'R', '.')
	renamed.OrigPath = "a.txt"
	conflict := fs("a.txt", 'U', 'U')
	conflict.Conflict = true
	tests := []struct {
		file  string
		want  Snapshot
		index map[string]string
	}{
		{"status_clean.z", onMain(), nil},
		{"status_modified.z", onMain(fs("a.txt", '.', 'M')), map[string]string{"a.txt": blobA}},
		{"status_staged.z", onMain(fs("a.txt", 'M', '.')), map[string]string{"a.txt": blobA2}},
		{"status_partial.z", onMain(fs("a.txt", 'M', 'M')), map[string]string{"a.txt": blobA2}},
		{"status_renamed.z", onMain(renamed), map[string]string{"renamed.txt": blobA}},
		{"status_deleted_both.z", onMain(fs("a.txt", '.', 'D'), fs("b.txt", 'D', '.')),
			map[string]string{"a.txt": blobA, "b.txt": "0000000000000000000000000000000000000000"}},
		{"status_untracked_nested.z", onMain(untracked("n/m/deep.txt"), untracked("top.txt")), nil},
		{"status_unmerged.z", Snapshot{OID: "bc962e7b563dd8bea1523a6b25422d170a31e05e", Branch: "main",
			Files: []model.FileStatus{conflict}}, nil},
		{"status_detached.z", Snapshot{OID: initOID, Detached: true}, nil},
		{"status_unborn.z", Snapshot{Unborn: true, Branch: "main", Files: []model.FileStatus{untracked("new.txt")}}, nil},
		{"status_upstream_ab.z", Snapshot{OID: "cea18e5421776ad4333b912b06e8597a0f6066d4", Branch: "main",
			Upstream: "origin/main", Ahead: 1, Behind: 1}, nil},
		{"status_path_with_space_newline.z", onMain(fs("b.txt", 'M', '.'), untracked("new\nline.txt"), untracked("with space.txt")),
			map[string]string{"b.txt": "206b37888d9b7affbbead76084a0419c3c868078"}},
	}
	for _, tc := range tests {
		t.Run(tc.file, func(t *testing.T) {
			got, err := ParseStatus(readTestdata(t, tc.file))
			if err != nil {
				t.Fatal(err)
			}
			got.HeadOID = nil // checked in TestParseStatusHeadOID
			tc.want.IndexOID = tc.index
			if tc.want.IndexOID == nil {
				tc.want.IndexOID = map[string]string{}
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got  %+v\nwant %+v", got, tc.want)
			}
		})
	}
}

func TestParseStatusHeadOID(t *testing.T) {
	got, err := ParseStatus(readTestdata(t, "status_staged.z"))
	if err != nil || got.HeadOID["a.txt"] != blobA {
		t.Fatalf("HeadOID = %v, %v", got.HeadOID, err)
	}
}

func TestEntriesMergeStagedDeletionWithUntrackedFile(t *testing.T) {
	s := Snapshot{Files: []model.FileStatus{fs("a", 'M', '.'), fs("x", 'D', '.'), untracked("x"), untracked("n")}}
	var got []string
	for _, e := range s.entries() {
		got = append(got, fmt.Sprintf("%c%c %s %t", e.X, e.Y, e.Path, e.alsoUntracked))
	}
	want := []string{"M. a false", "D. x true", "?? n false"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("entries = %q", got)
	}
}

func TestParseStatusRejectsBadInput(t *testing.T) {
	full := readTestdata(t, "status_renamed.z")
	bad := map[string][]byte{
		"truncated":           full[:len(full)-3],
		"rename without orig": []byte("# branch.oid " + initOID + "\x002 R. N... 100644 100644 100644 a b R100 x\x00"),
		"short ordinary":      []byte("1 .M N... 100644\x00"),
		"garbage":             []byte("hello\x00"),
		"empty entry":         []byte("\x00\x00"),
	}
	for name, in := range bad {
		if _, err := ParseStatus(in); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	s, err := ParseStatus([]byte("# branch.future something\x00# branch.oid (initial)\x00"))
	if err != nil || !s.Unborn {
		t.Errorf("unknown header: %+v, %v", s, err)
	}
}
