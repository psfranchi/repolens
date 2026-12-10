//go:build linux

package gitsrc

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/psfranchi/repolens/internal/model"
)

// watched is a running collector with watching on.
type watched struct {
	*live
	id    string
	polls atomic.Int64
}

// startWatched monitors dir with filesystem events and waits for the
// watches to be set up (the first poll after Initial). The interval is an
// hour unless given: polls come from events and rescans only.
func startWatched(t *testing.T, dir string, opt WatchOptions, interval time.Duration) *watched {
	t.Helper()
	repos, err := Discover(context.Background(), []string{dir})
	if err != nil {
		t.Fatal(err)
	}
	if interval == 0 {
		interval = time.Hour
	}
	opt.Enabled = true
	w := &watched{live: &live{t: t, st: model.NewState(), msg: make(chan any, 1024)}, id: WorktreeID(repos[0].Name, dir)}
	w.c = NewWith(repos, interval, func(ctx context.Context, m any) { sendTo(ctx, w.msg, m) }, Options{Watch: opt})
	w.c.polled = func(string) { w.polls.Add(1) }
	ups, err := w.c.Initial(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range ups {
		w.st.ApplyUpdate(u)
	}
	ctx, cancel := context.WithCancel(context.Background())
	w.c.Start(ctx)
	t.Cleanup(func() { cancel(); w.c.Close() })
	w.waitPolls(2)
	return w
}

func (w *watched) waitPolls(n int64) {
	w.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for w.polls.Load() < n {
		if time.Now().After(deadline) {
			w.t.Fatalf("%d polls, want %d", w.polls.Load(), n)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// set is the checkout's watch set.
func (w *watched) set() *watchSet {
	w.c.watch.mu.Lock()
	defer w.c.watch.mu.Unlock()
	for s := range w.c.watch.sets {
		return s
	}
	w.t.Fatal("no watch set")
	return nil
}

func (w *watched) status(path string) (model.FileStatus, bool) {
	wt, _ := w.st.Worktree(w.id)
	for _, f := range wt.Status {
		if f.Path == path {
			return f, true
		}
	}
	return model.FileStatus{}, false
}

func (w *watched) hasStatus(path string) func() bool {
	return func() bool { _, ok := w.status(path); return ok }
}

func mkdir(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestWatchWriteWakesPoll(t *testing.T) {
	liveEnv(t)
	dir := committedRepo(t, map[string]string{"a.txt": "a\n"})
	w := startWatched(t, dir, WatchOptions{Rescan: time.Hour}, 0)
	start := time.Now()
	write(t, dir, "a.txt", "b\n")
	w.waitFor("edit", w.hasStatus("a.txt"))
	if took := time.Since(start); took > time.Second {
		t.Fatalf("edit seen after %v, want <= 1s", took)
	}
	if wt, _ := w.st.Worktree(w.id); !wt.Watched {
		t.Fatal("watched checkout not reported as watched")
	}
}

func TestWatchNewSubdir(t *testing.T) {
	liveEnv(t)
	dir := committedRepo(t, map[string]string{"a.txt": "a\n"})
	w := startWatched(t, dir, WatchOptions{Rescan: time.Hour}, 0)
	deep := filepath.Join(dir, "sub", "deeper")
	mkdir(t, deep)
	write(t, deep, "f.txt", "f\n")
	w.waitFor("file in new dir", w.hasStatus("sub/deeper/f.txt"))
	s := w.set()
	w.waitFor("watch on new dirs", func() bool { return len(s.under(deep)) == 1 })
	// Only the new watch can report this one: there is no rescan.
	write(t, deep, "g.txt", "g\n")
	w.waitFor("file via new watch", w.hasStatus("sub/deeper/g.txt"))
}

func TestWatchSkipsIgnoredNestedAndSymlinks(t *testing.T) {
	liveEnv(t)
	dir := committedRepo(t, map[string]string{".gitignore": "build/\n", "src/a.txt": "a\n"})
	mkdir(t, filepath.Join(dir, "build", "x", "y"))
	write(t, filepath.Join(dir, "build"), "out.o", "o\n")
	nested := filepath.Join(dir, "vendor", "lib")
	mkdir(t, filepath.Dir(nested))
	gitT(t, filepath.Dir(nested), "init", "-q", nested)
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	w := startWatched(t, dir, WatchOptions{Rescan: time.Hour}, 0)
	s := w.set()
	git := filepath.Join(dir, ".git")
	want := []string{dir, git, filepath.Join(git, "logs"), filepath.Join(dir, "src"), filepath.Join(dir, "vendor"),
		filepath.Join(git, "refs"), filepath.Join(git, "refs", "heads"), filepath.Join(git, "refs", "tags")}
	sort.Strings(want)
	if got := s.all(); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("watched %v\nwant    %v", got, want)
	}
	if len(s.all()) != 8 {
		t.Fatalf("count = %d", len(s.all()))
	}

	// New directories: an ignored one and a symlink get no watch.
	mkdir(t, filepath.Join(dir, "build2"))
	write(t, dir, ".gitignore", "build/\nbuild2/\n")
	if err := os.Symlink(outside, filepath.Join(dir, "src", "link2")); err != nil {
		t.Fatal(err)
	}
	mkdir(t, filepath.Join(dir, "build", "new"))
	mkdir(t, filepath.Join(dir, "src", "new"))
	write(t, filepath.Join(dir, "src", "new"), "n.txt", "n\n")
	w.waitFor("new file", w.hasStatus("src/new/n.txt"))
	for _, d := range s.all() {
		d = strings.TrimPrefix(d, dir)
		if strings.Contains(d, "build") || strings.Contains(d, "link") || strings.Contains(d, "lib") {
			t.Errorf("watching %s", d)
		}
	}
}

func TestWatchGitAddAndCommitWake(t *testing.T) {
	liveEnv(t)
	dir := committedRepo(t, map[string]string{"a.txt": "a\n"})
	w := startWatched(t, dir, WatchOptions{Rescan: time.Hour}, 0)
	write(t, dir, "a.txt", "b\n")
	w.waitFor("edit", func() bool { f, ok := w.status("a.txt"); return ok && f.Y == 'M' })
	gitT(t, dir, "add", "a.txt")
	w.waitFor("staged", func() bool { f, ok := w.status("a.txt"); return ok && f.X == 'M' && f.Y == '.' })
	gitT(t, dir, "commit", "-qm", "b")
	head := strings.TrimSpace(gitT(t, dir, "rev-parse", "--short=7", "HEAD"))
	w.waitFor("commit", func() bool {
		wt, _ := w.st.Worktree(w.id)
		return wt.Head == head && len(wt.Status) == 0
	})
}

func TestWatchBurstIsDebounced(t *testing.T) {
	liveEnv(t)
	dir := committedRepo(t, map[string]string{"a.txt": "a\n"})
	w := startWatched(t, dir, WatchOptions{Rescan: time.Hour}, 0)
	before := w.polls.Load()
	start := time.Now()
	for i := 0; i < 500; i++ {
		write(t, dir, "a.txt", strings.Repeat("x", i)+"\n")
		if want := time.Duration(i) * 200 * time.Millisecond / 500; time.Since(start) < want {
			time.Sleep(want - time.Since(start))
		}
	}
	w.waitFor("edit", w.hasStatus("a.txt"))
	time.Sleep(1500 * time.Millisecond)
	if n := w.polls.Load() - before; n < 1 || n > 3 {
		t.Fatalf("500 writes in %v caused %d polls, want 1..3", time.Since(start), n)
	}
}

func TestWatchBudgetFallsBackToPolling(t *testing.T) {
	liveEnv(t)
	dir := committedRepo(t, map[string]string{"a.txt": "a\n", "sub/b.txt": "b\n"})
	w := startWatched(t, dir, WatchOptions{Rescan: time.Hour, MaxWatches: 2}, 30*time.Millisecond)
	w.waitFor("label", func() bool { wt, _ := w.st.Worktree(w.id); return wt.WatchMode == modeLimit })
	if n := len(w.set().all()); n != 0 {
		t.Fatalf("polling checkout holds %d watches", n)
	}
	if wt, _ := w.st.Worktree(w.id); wt.Watched {
		t.Fatal("polling checkout reported as watched")
	}
	write(t, filepath.Join(dir, "sub"), "b.txt", "c\n")
	w.waitFor("edit by polling", w.hasStatus("sub/b.txt"))
}

// overflowSource injects errors into a real event source.
type overflowSource struct {
	eventSource
	errs chan error
}

func (s overflowSource) Errors() <-chan error { return s.errs }

func TestWatchOverflowRescans(t *testing.T) {
	liveEnv(t)
	dir := committedRepo(t, map[string]string{"sub/a.txt": "a\n"})
	errs := make(chan error, 1)
	src := func() (eventSource, error) {
		s, err := newFSSource()
		return overflowSource{s, errs}, err
	}
	w := startWatched(t, dir, WatchOptions{Rescan: time.Hour, source: src}, 0)
	s := w.set()
	sub := filepath.Join(dir, "sub")
	n := len(s.all())
	s.drop([]string{sub}) // as if its events had been lost
	before := w.polls.Load()
	errs <- fsnotify.ErrEventOverflow
	w.waitPolls(before + 1)
	if len(s.all()) != n || len(s.under(sub)) != 1 {
		t.Fatalf("after overflow: %v", s.all())
	}
}

func TestWatchRemovedDirNoErrorLoop(t *testing.T) {
	liveEnv(t)
	dir := committedRepo(t, map[string]string{"a.txt": "a\n", "sub/deep/b.txt": "b\n"})
	w := startWatched(t, dir, WatchOptions{Rescan: time.Hour}, 0)
	s := w.set()
	sub := filepath.Join(dir, "sub")
	if err := os.RemoveAll(sub); err != nil {
		t.Fatal(err)
	}
	w.waitFor("deletion", func() bool { f, ok := w.status("sub/deep/b.txt"); return ok && f.Y == 'D' })
	w.waitFor("watches dropped", func() bool { return len(s.under(sub)) == 0 })
	settled := w.polls.Load()
	time.Sleep(500 * time.Millisecond)
	if n := w.polls.Load() - settled; n > 1 {
		t.Fatalf("%d polls after the removal settled", n)
	}
	if wt, _ := w.st.Worktree(w.id); wt.Err != "" {
		t.Fatalf("error after removal: %s", wt.Err)
	}
}

func TestWatchCloseLeavesNoGoroutines(t *testing.T) {
	liveEnv(t)
	dir := committedRepo(t, map[string]string{"a.txt": "a\n"})
	baseline := runtime.NumGoroutine()
	repos, err := Discover(context.Background(), []string{dir})
	if err != nil {
		t.Fatal(err)
	}
	c := NewWith(repos, time.Hour, func(context.Context, any) {}, Options{Watch: WatchOptions{Enabled: true}})
	polls := make(chan struct{}, 16)
	c.polled = func(string) {
		select {
		case polls <- struct{}{}:
		default:
		}
	}
	if _, err := c.Initial(context.Background()); err != nil {
		t.Fatal(err)
	}
	c.Start(context.Background())
	<-polls
	<-polls // watches set up
	write(t, dir, "a.txt", "b\n")
	<-polls
	c.Close()
	deadline := time.Now().Add(2 * time.Second)
	for runtime.NumGoroutine() > baseline {
		if time.Now().After(deadline) {
			buf := make([]byte, 1<<16)
			t.Fatalf("goroutines after Close = %d, baseline %d\n%s", runtime.NumGoroutine(), baseline, buf[:runtime.Stack(buf, true)])
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// mutedSource forwards a real source's events, dropping them while muted
// (as an event queue overflow would), and injects errors.
type mutedSource struct {
	eventSource
	events chan fsnotify.Event
	errs   chan error
	muted  *atomic.Bool
}

func (s mutedSource) Events() <-chan fsnotify.Event { return s.events }
func (s mutedSource) Errors() <-chan error          { return s.errs }

// A directory replaced while its events were lost is watched again after
// the overflow rescan: its recorded watch followed the old directory.
func TestWatchOverflowReinstallsReplacedDir(t *testing.T) {
	liveEnv(t)
	dir := committedRepo(t, map[string]string{"sub/a.txt": "a\n"})
	muted := &atomic.Bool{}
	errs := make(chan error, 1)
	src := func() (eventSource, error) {
		s, err := newFSSource()
		if err != nil {
			return nil, err
		}
		ms := mutedSource{eventSource: s, events: make(chan fsnotify.Event, 1024), errs: errs, muted: muted}
		go func() {
			for ev := range s.Events() {
				if !muted.Load() {
					ms.events <- ev
				}
			}
			close(ms.events)
		}()
		return ms, nil
	}
	w := startWatched(t, dir, WatchOptions{Rescan: time.Hour, source: src}, 0)
	sub := filepath.Join(dir, "sub")
	muted.Store(true)
	if err := os.Rename(sub, filepath.Join(dir, "old")); err != nil {
		t.Fatal(err)
	}
	mkdir(t, sub)
	time.Sleep(100 * time.Millisecond)
	muted.Store(false)
	before := w.polls.Load()
	errs <- fsnotify.ErrEventOverflow
	w.waitPolls(before + 1)
	w.drain(300 * time.Millisecond)
	write(t, sub, "new.txt", "n\n")
	w.waitFor("edit in the replaced dir", w.hasStatus("sub/new.txt"))
}

// A new directory whose name starts with ".." is inside the checkout and
// watched like any other.
func TestWatchNewDotDotNamedDir(t *testing.T) {
	liveEnv(t)
	dir := committedRepo(t, map[string]string{"a.txt": "a\n"})
	w := startWatched(t, dir, WatchOptions{Rescan: time.Hour}, 0)
	mkdir(t, filepath.Join(dir, "..cache", "x"))
	write(t, filepath.Join(dir, "..cache", "x"), "f1", "1\n")
	w.waitFor("first file", w.hasStatus("..cache/x/f1"))
	w.drain(300 * time.Millisecond)
	write(t, filepath.Join(dir, "..cache", "x"), "f2", "2\n")
	w.waitFor("second file", w.hasStatus("..cache/x/f2"))
}

// Ref updates in the common git dir (a remote-tracking ref, packed-refs)
// wake every checkout of the repository, linked worktrees included.
func TestWatchCommonRefsWakeLinkedWorktrees(t *testing.T) {
	liveEnv(t)
	dir := committedRepo(t, map[string]string{"a.txt": "a\n"})
	feat := filepath.Join(filepath.Dir(dir), "feat")
	gitT(t, dir, "worktree", "add", "-q", "-b", "feat", feat)
	gitT(t, dir, "update-ref", "refs/remotes/origin/feat", "HEAD")
	repos, err := Discover(context.Background(), []string{dir})
	if err != nil {
		t.Fatal(err)
	}
	featID := WorktreeID(repos[0].Name, feat)
	var featPolls atomic.Int64
	c := NewWith(repos, time.Hour, func(context.Context, any) {}, Options{Watch: WatchOptions{Enabled: true, Rescan: time.Hour}})
	c.polled = func(id string) {
		if id == featID {
			featPolls.Add(1)
		}
	}
	if _, err := c.Initial(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	c.Start(ctx)
	t.Cleanup(func() { cancel(); c.Close() })
	wait := func(n int64, what string) {
		deadline := time.Now().Add(5 * time.Second)
		for featPolls.Load() < n {
			if time.Now().After(deadline) {
				t.Fatalf("linked worktree not polled after %s (%d polls)", what, featPolls.Load())
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	wait(2, "start")
	time.Sleep(300 * time.Millisecond)
	before := featPolls.Load()
	gitT(t, dir, "commit", "-q", "--allow-empty", "-m", "remote moves")
	time.Sleep(300 * time.Millisecond)
	before = featPolls.Load()
	gitT(t, dir, "update-ref", "refs/remotes/origin/feat", "HEAD")
	wait(before+1, "a remote-tracking ref update")
	time.Sleep(300 * time.Millisecond)
	before = featPolls.Load()
	gitT(t, dir, "pack-refs", "--all")
	wait(before+1, "pack-refs")
}
