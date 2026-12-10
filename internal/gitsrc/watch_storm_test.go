package gitsrc

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/fsnotify/fsnotify"
)

type nullSource struct{}

func (nullSource) Add(string) error              { return nil }
func (nullSource) Remove(string) error           { return nil }
func (nullSource) Events() <-chan fsnotify.Event { return nil }
func (nullSource) Errors() <-chan error          { return nil }
func (nullSource) Close() error                  { return nil }

// Event storms cost bounded memory: pending paths are deduplicated and
// capped (past the cap the next update replans instead), and a checkout
// that fell back to polling queues nothing.
func TestWatchEventStormBounded(t *testing.T) {
	root := t.TempDir()
	w := &watcher{src: nullSource{}, budget: 100, sets: map[*watchSet]bool{}}
	s := w.join(root)
	d := filepath.Join(root, "d")
	if err := os.Mkdir(d, 0o755); err != nil {
		t.Fatal(err)
	}
	for range 1000 {
		s.event(fsnotify.Event{Name: d, Op: fsnotify.Create})
	}
	if created, _ := s.pending(); len(created) != 1 {
		t.Fatalf("%d pending paths for one directory", len(created))
	}
	for i := range maxPendingPaths + 10 {
		p := filepath.Join(root, fmt.Sprint(i))
		if err := os.Mkdir(p, 0o755); err != nil {
			t.Fatal(err)
		}
		s.event(fsnotify.Event{Name: p, Op: fsnotify.Create})
	}
	if created, _ := s.pending(); len(created) > maxPendingPaths {
		t.Fatalf("%d pending paths, cap %d", len(created), maxPendingPaths)
	}
	select {
	case <-s.rescan:
	default:
		t.Fatal("overflowing pending paths did not ask for a replan")
	}
	s.fallback(modeLimit)
	s.event(fsnotify.Event{Name: d, Op: fsnotify.Create})
	if created, _ := s.pending(); len(created) != 0 {
		t.Fatalf("polling checkout queued %d paths", len(created))
	}
}

// A watch whose path runs through a symlinked ancestor (swapped in after
// planning) is dropped: it would watch a directory outside the checkout.
func TestWatchAddRefusesSymlinkedAncestor(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(outside, "a", "b"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "a"), filepath.Join(root, "a")); err != nil {
		t.Fatal(err)
	}
	w := &watcher{src: nullSource{}, budget: 100, sets: map[*watchSet]bool{}}
	s := w.join(root)
	if err := s.add(filepath.Join(root, "a", "b")); err != nil {
		t.Fatal(err)
	}
	if got := s.all(); len(got) != 0 {
		t.Fatalf("watching through a symlinked ancestor: %v", got)
	}
}

type countingSource struct {
	nullSource
	adds, removes map[string]int
}

func (c countingSource) Add(p string) error    { c.adds[p]++; return nil }
func (c countingSource) Remove(p string) error { c.removes[p]++; return nil }

// Overlapping checkouts (a worktree nested in another) share a watch: it is
// charged to the budget once and removed only when its last user drops it.
func TestWatchSharedAcrossOverlappingSets(t *testing.T) {
	root := t.TempDir()
	sandbox := filepath.Join(root, "sandbox")
	if err := os.Mkdir(sandbox, 0o755); err != nil {
		t.Fatal(err)
	}
	src := countingSource{adds: map[string]int{}, removes: map[string]int{}}
	w := &watcher{src: src, budget: 100, sets: map[*watchSet]bool{}}
	outer, nested := w.join(root), w.join(sandbox)
	for _, s := range []*watchSet{outer, nested} {
		if err := s.add(sandbox); err != nil {
			t.Fatal(err)
		}
	}
	if w.used != 1 || src.adds[sandbox] != 1 {
		t.Fatalf("shared watch: used %d, backend adds %d", w.used, src.adds[sandbox])
	}
	outer.drop([]string{sandbox})
	if src.removes[sandbox] != 0 || len(nested.all()) != 1 {
		t.Fatalf("outer drop removed the nested checkout's watch")
	}
	nested.drop([]string{sandbox})
	if src.removes[sandbox] != 1 || w.used != 0 {
		t.Fatalf("last drop: removes %d used %d", src.removes[sandbox], w.used)
	}
}
