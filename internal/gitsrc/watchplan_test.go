package gitsrc

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestInotifyBudget(t *testing.T) {
	tests := []struct {
		name, contents string
		fraction       float64
		want           int
		wantErr        bool
	}{
		{"fraction", " 27\n", 0.25, 6, false},
		{"floor", "3\n", 0.25, 1, false},
		{"missing", "", 0.25, 0, true},
		{"empty", "", 0.25, 0, true},
		{"garbage", "12 watches\n", 0.25, 0, true},
		{"zero", "0\n", 0.25, 0, true},
		{"negative", "-10\n", 0.25, 0, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "max_user_watches")
			if tc.name != "missing" {
				if err := os.WriteFile(path, []byte(tc.contents), 0600); err != nil {
					t.Fatal(err)
				}
			}
			got, err := InotifyBudget(path, tc.fraction)
			if got != tc.want || (err != nil) != tc.wantErr {
				t.Fatalf("InotifyBudget = %d, %v; want %d, error=%t", got, err, tc.want, tc.wantErr)
			}
		})
	}
}

func TestParseIgnoredDirs(t *testing.T) {
	fixture := readTestdata(t, "watch_status_ignored.z")
	tests := []struct {
		name string
		data []byte
		want []string
	}{
		{"fixture", fixture, []string{"ignored dir"}},
		{"empty", nil, nil},
		{"mixed", []byte("! z/\x002 rename\x00! orig/\x001 ordinary\x00u conflict\x00? untracked/\x00! file\x00! a/new\nline/\x00"), []string{"a/new\nline", "z"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseIgnoredDirs(tc.data)
			if err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("ParseIgnoredDirs = %q, %v; want %q", got, err, tc.want)
			}
		})
	}
	for _, cut := range [][]byte{fixture[:len(fixture)-1], []byte("2 rename\x00"), []byte("2 rename\x00source")} {
		if _, err := ParseIgnoredDirs(cut); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("ParseIgnoredDirs(%q) error = %v; want unexpected EOF", cut, err)
		}
	}
}

func TestPlanWatches(t *testing.T) {
	root := t.TempDir()
	for _, path := range []string{".git/objects", "ignored/child", "ignored-sibling", "kept/child", "nested-dir/.git", "nested-file/child"} {
		if err := os.MkdirAll(filepath.Join(root, path), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "nested-file", ".git"), []byte("gitdir: elsewhere\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(root, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	wantDirs := []string{root, filepath.Join(root, "ignored-sibling"), filepath.Join(root, "kept"), filepath.Join(root, "kept", "child")}
	ignored := []string{"ignored", "ignored/child"}
	tests := []struct {
		name          string
		budget        int
		ok            bool
		dirs, skipped []string
	}{
		{"exact budget", len(wantDirs), true, wantDirs, []string{"ignored", "nested-dir", "nested-file"}},
		{"exceeded", 2, false, wantDirs[:2], []string{"ignored"}},
		{"zero", 0, false, nil, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok, err := PlanWatches(root, ignored, tc.budget)
			want := WatchPlan{Dirs: tc.dirs, Skipped: tc.skipped}
			if err != nil || ok != tc.ok || !reflect.DeepEqual(got, want) {
				t.Fatalf("PlanWatches = %+v, %t, %v; want %+v, %t", got, ok, err, want, tc.ok)
			}
		})
	}
}

// Planning stops when its context ends (Close during a large rebuild).
func TestPlanWatchesCancelled(t *testing.T) {
	root := t.TempDir()
	for i := range 50 {
		if err := os.MkdirAll(filepath.Join(root, "d", string(rune('a'+i%26)), "x"+string(rune('a'+i/26))), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, ok, err := PlanWatchesContext(ctx, root, nil, 1000); err == nil || ok {
		t.Fatalf("cancelled plan: ok %v err %v", ok, err)
	}
}
