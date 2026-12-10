package gitsrc

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/fsnotify/fsnotify"
)

// Filesystem-event wakeups. With watching on, a checkout is polled when
// something in it changes instead of every interval: one shared inotify
// watcher per collector watches every directory git would show files from
// (ignored directories and nested repositories excluded) plus the
// checkout's git dir and its logs/ (index, HEAD and reflog writes: staging
// and commits). Events are routed to their checkout by longest path
// prefix. A safety rescan replans the watches and polls every Rescan.
//
// The watcher only lists directories: it never reads file contents and
// never follows a symlinked directory.

// Defaults of the wake policy.
const (
	watchDebounce = 150 * time.Millisecond // quiet time that ends a burst
	watchMaxDelay = time.Second            // longest wait after a burst's first event
	watchRescan   = 30 * time.Second
)

// Labels of a checkout that polls although watching is on.
const (
	modeLimit       = "polling: inotify limit"
	modeUnavailable = "polling: watcher unavailable"
)

// WatchOptions configure filesystem-event wakeups (Linux only; elsewhere,
// or when disabled, checkouts poll every interval).
type WatchOptions struct {
	Enabled bool
	// Rescan is the safety rescan period; <= 0 means 30s.
	Rescan time.Duration
	// MaxWatches bounds the watches of the whole collector; <= 0 means a
	// quarter of the system limit (DefaultWatchBudget).
	MaxWatches int

	debounce, maxDelay time.Duration               // tests shorten these; 0 = defaults
	source             func() (eventSource, error) // tests wrap the event source; nil = inotify
}

// eventSource is the part of fsnotify.Watcher the collector uses.
type eventSource interface {
	Add(path string) error
	Remove(path string) error
	Events() <-chan fsnotify.Event
	Errors() <-chan error
	Close() error
}

// errNoWatcher: this platform has no supported event source.
var errNoWatcher = errors.New("filesystem events not supported here")

// errBudget: another watch would exceed MaxWatches.
var errBudget = errors.New("watch budget exhausted")

// limitError reports whether an error means the system (or our budget)
// ran out of watches or descriptors.
func limitError(err error) bool {
	return errors.Is(err, errBudget) || errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EMFILE)
}

// watcher is the collector's shared event source and its routing table.
type watcher struct {
	src                eventSource
	budget             int
	debounce, maxDelay time.Duration
	rescan             time.Duration

	mu   sync.Mutex
	used int                    // backend watches (shared ones count once)
	refs map[string]int         // sets holding each watched path
	ids  map[string]os.FileInfo // identity of each path's backend watch
	sets map[*watchSet]bool
}

func newWatcher(opt WatchOptions) (*watcher, error) {
	source := opt.source
	if source == nil {
		source = newFSSource
	}
	src, err := source()
	if err != nil {
		return nil, err
	}
	w := &watcher{src: src, budget: opt.MaxWatches, debounce: opt.debounce, maxDelay: opt.maxDelay,
		rescan: opt.Rescan, sets: map[*watchSet]bool{}, refs: map[string]int{}, ids: map[string]os.FileInfo{}}
	if w.budget <= 0 {
		w.budget = DefaultWatchBudget()
	}
	if w.debounce <= 0 {
		w.debounce = watchDebounce
	}
	if w.maxDelay <= 0 {
		w.maxDelay = watchMaxDelay
	}
	if w.rescan <= 0 {
		w.rescan = watchRescan
	}
	return w, nil
}

// unwatchedMode is the label of checkouts that poll because the watcher
// could not start.
func unwatchedMode(err error) string {
	switch {
	case errors.Is(err, errNoWatcher):
		return ""
	case limitError(err):
		return modeLimit
	}
	return modeUnavailable
}

// run routes events until ctx is done. An event queue overflow lost
// events: every checkout rescans at once.
func (w *watcher) run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-w.src.Events():
			if !ok {
				return
			}
			for _, s := range w.route(ev.Name) {
				s.event(ev)
			}
		case err, ok := <-w.src.Errors():
			if !ok {
				return
			}
			if errors.Is(err, fsnotify.ErrEventOverflow) {
				w.mu.Lock()
				for s := range w.sets {
					signal(s.rescan)
				}
				w.mu.Unlock()
			}
		}
	}
}

// route finds the set whose checkout or git dir is the longest prefix of
// path: a linked worktree nested in another checkout gets its own events.
// A ref update in a common git dir (refs/, packed-refs) also goes to every
// other checkout of that repository: branches and upstreams are shared.
func (w *watcher) route(path string) []*watchSet {
	w.mu.Lock()
	defer w.mu.Unlock()
	var best *watchSet
	n := -1
	var out []*watchSet
	for s := range w.sets {
		for _, root := range []string{s.root, s.gitdir} {
			if len(root) > n && inside(path, root) {
				best, n = s, len(root)
			}
		}
	}
	if best != nil {
		out = append(out, best)
	}
	for s := range w.sets {
		if s != best && sharedRef(path, s.common) {
			out = append(out, s)
		}
	}
	return out
}

// sharedRef reports whether path is a ref store of the common git dir.
func sharedRef(path, common string) bool {
	return common != "" && (path == filepath.Join(common, "packed-refs") || inside(path, filepath.Join(common, "refs")))
}

// inside reports whether path is root or below it.
func inside(path, root string) bool {
	if root == "" {
		return false
	}
	return path == root || strings.HasPrefix(path, root+string(filepath.Separator))
}

// join registers a checkout.
func (w *watcher) join(root string) *watchSet {
	s := &watchSet{w: w, root: filepath.Clean(root), dirs: map[string]os.FileInfo{},
		wake: make(chan struct{}, 1), rescan: make(chan struct{}, 1)}
	w.mu.Lock()
	w.sets[s] = true
	if w.refs == nil {
		w.refs, w.ids = map[string]int{}, map[string]os.FileInfo{}
	}
	w.mu.Unlock()
	return s
}

func signal(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

// watchSet is one checkout's watches and pending wakeups. dirs, root and
// gitdir are guarded by the watcher's mutex; the burst fields by mu; mode
// belongs to the checkout's loop.
type watchSet struct {
	w      *watcher
	root   string
	gitdir string
	common string                 // the repository's common git dir (refs shared by its checkouts)
	dirs   map[string]os.FileInfo // watched directory → its identity when watched

	wake   chan struct{} // an event arrived
	rescan chan struct{} // events were lost: rescan now

	mu          sync.Mutex
	first, last time.Time       // the current burst
	created     []string        // directories created since the last poll
	gone        []string        // watched directories removed or renamed since the last poll
	queued      map[string]bool // created and gone, deduplicated

	mode    string      // non-empty: this checkout polls (the label it shows)
	polling atomic.Bool // mode is set: events are ignored
}

// maxPendingPaths caps the directories queued between polls; past it the
// checkout's next wake is a full replan.
const maxPendingPaths = 1024

// event records an event for the checkout's loop. Only metadata is read:
// whether a created path is a real directory (not a symlink to one).
func (s *watchSet) event(ev fsnotify.Event) {
	if s.polling.Load() {
		return // the checkout polls; its interval covers the change
	}
	s.mu.Lock()
	known := s.queued["c"+ev.Name]
	s.mu.Unlock()
	var dir bool
	if ev.Has(fsnotify.Create) && !known && !s.inGitdir(ev.Name) {
		fi, err := os.Lstat(ev.Name)
		dir = err == nil && fi.IsDir()
	}
	watchedGone := (ev.Has(fsnotify.Remove) || ev.Has(fsnotify.Rename)) && s.watches(ev.Name)
	now := time.Now()
	s.mu.Lock()
	if s.first.IsZero() {
		s.first = now
	}
	s.last = now
	full := false
	for _, q := range []struct {
		on   bool
		list *[]string
		key  string
	}{{dir, &s.created, "c" + ev.Name}, {watchedGone, &s.gone, "g" + ev.Name}} {
		switch {
		case !q.on || s.queued[q.key]:
		case len(s.created)+len(s.gone) >= maxPendingPaths:
			full = true
		default:
			if s.queued == nil {
				s.queued = map[string]bool{}
			}
			s.queued[q.key] = true
			*q.list = append(*q.list, ev.Name)
		}
	}
	s.mu.Unlock()
	if full {
		signal(s.rescan) // too much to follow one by one: replan
	}
	signal(s.wake)
}

// watches reports whether path is a watched directory.
func (s *watchSet) watches(path string) bool {
	s.w.mu.Lock()
	defer s.w.mu.Unlock()
	_, ok := s.dirs[path]
	return ok
}

func (s *watchSet) inGitdir(path string) bool {
	s.w.mu.Lock()
	defer s.w.mu.Unlock()
	return inside(path, s.gitdir)
}

// settle waits for the current burst to end: debounce after its last
// event, at most maxDelay after its first. It returns false when there is
// nothing to poll for (the burst was already covered) or ctx is done.
func (s *watchSet) settle(ctx context.Context) bool {
	for {
		s.mu.Lock()
		first, last := s.first, s.last
		if first.IsZero() {
			s.mu.Unlock()
			return false
		}
		due := last.Add(s.w.debounce)
		if limit := first.Add(s.w.maxDelay); limit.Before(due) {
			due = limit
		}
		wait := time.Until(due)
		if wait <= 0 {
			// Events from now on start a new burst and another poll.
			s.first, s.last = time.Time{}, time.Time{}
			s.mu.Unlock()
			return true
		}
		s.mu.Unlock()
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return false
		case <-t.C:
		}
	}
}

// pending takes the directories created and paths gone since last time.
func (s *watchSet) pending() (created, gone []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	created, gone = s.created, s.gone
	s.created, s.gone, s.queued = nil, nil, nil
	return created, gone
}

// add watches a directory, within the collector's budget. Watches are
// shared: overlapping checkouts (a worktree nested in another) hold one
// backend watch, charged once and removed when its last holder drops it.
// A shared watch whose path now names another directory is reinstalled.
func (s *watchSet) add(path string) error {
	w := s.w
	w.mu.Lock()
	if _, ok := s.dirs[path]; ok {
		w.mu.Unlock()
		return nil
	}
	first := w.refs[path] == 0
	if first && w.used >= w.budget {
		w.mu.Unlock()
		return errBudget
	}
	if first {
		w.used++
	}
	w.refs[path]++
	s.dirs[path] = nil
	was := w.ids[path]
	w.mu.Unlock()
	if first {
		if err := w.src.Add(path); err != nil {
			s.forget(path)
			return err
		}
	}
	// inotify follows symlinks: a directory swapped for one since it was
	// listed must not stay watched.
	fi, err := os.Lstat(path)
	if err != nil || !fi.IsDir() || !s.realPath(path) {
		s.drop([]string{path})
		return nil
	}
	if !first && (was == nil || !os.SameFile(was, fi)) {
		_ = w.src.Remove(path) // the backend watch follows the old directory
		if err := w.src.Add(path); err != nil {
			s.drop([]string{path})
			return err
		}
	}
	w.mu.Lock()
	if _, ok := s.dirs[path]; ok {
		s.dirs[path] = fi
		w.ids[path] = fi
	}
	w.mu.Unlock()
	return nil
}

// realPath reports whether every directory between the checkout root (or
// its git dir, or common git dir) and path is a real directory, not a symlink swapped in
// since the plan: inotify would follow it out of the checkout.
func (s *watchSet) realPath(path string) bool {
	s.w.mu.Lock()
	base := s.root
	for _, b := range []string{s.gitdir, s.common} {
		if !inside(path, base) && inside(path, b) {
			base = b
		}
	}
	s.w.mu.Unlock()
	rel, err := filepath.Rel(base, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	cur := base
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		if part == "." {
			continue
		}
		cur = filepath.Join(cur, part)
		if fi, err := os.Lstat(cur); err != nil || !fi.IsDir() {
			return false
		}
	}
	return true
}

// replaced lists the watched directories that are no longer the directory
// that was watched (renamed away and recreated, or gone): the kernel watch
// follows the old inode.
func (s *watchSet) replaced() []string {
	s.w.mu.Lock()
	dirs := make(map[string]os.FileInfo, len(s.dirs))
	for d, fi := range s.dirs {
		dirs[d] = fi
	}
	s.w.mu.Unlock()
	var out []string
	for d, was := range dirs {
		if now, err := os.Lstat(d); was != nil && (err != nil || !os.SameFile(was, now)) {
			out = append(out, d)
		}
	}
	return out
}

// forget removes a path from the set's books; last reports whether no
// other set holds its watch (the backend watch should go).
func (s *watchSet) forget(path string) (last bool) {
	w := s.w
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, ok := s.dirs[path]; !ok {
		return false
	}
	delete(s.dirs, path)
	if w.refs[path]--; w.refs[path] > 0 {
		return false
	}
	delete(w.refs, path)
	delete(w.ids, path)
	w.used--
	return true
}

// drop stops watching paths. The kernel may already have dropped a
// watch on a deleted directory: errors are ignored.
func (s *watchSet) drop(paths []string) {
	for _, p := range paths {
		if s.forget(p) {
			_ = s.w.src.Remove(p)
		}
	}
}

// under lists the watched directories at or below one of the paths.
func (s *watchSet) under(paths ...string) []string {
	s.w.mu.Lock()
	defer s.w.mu.Unlock()
	var out []string
	for d := range s.dirs {
		for _, p := range paths {
			if inside(d, p) {
				out = append(out, d)
				break
			}
		}
	}
	sort.Strings(out)
	return out
}

// all lists the watched directories.
func (s *watchSet) all() []string {
	s.w.mu.Lock()
	defer s.w.mu.Unlock()
	out := make([]string, 0, len(s.dirs))
	for d := range s.dirs {
		out = append(out, d)
	}
	sort.Strings(out)
	return out
}

// free is how many more watches the collector's budget allows.
func (s *watchSet) free() int {
	s.w.mu.Lock()
	defer s.w.mu.Unlock()
	return s.w.budget - s.w.used
}

// fallback gives up watching: the checkout polls every interval, labelled.
func (s *watchSet) fallback(mode string) {
	s.mode = mode
	s.polling.Store(true)
	s.drop(s.all())
}

// leave drops every watch and unregisters the checkout.
func (s *watchSet) leave() {
	s.drop(s.all())
	s.w.mu.Lock()
	delete(s.w.sets, s)
	s.w.mu.Unlock()
}

// ignoredDirs lists the ignored directories git reports below the
// pathspecs (all of the checkout when there are none), relative to the
// checkout root. Submodules are not inspected.
func ignoredDirs(ctx context.Context, dir string, g *guard, rels []string) ([]string, error) {
	args := []string{"status", "--porcelain=v2", "-z", "--ignored=matching", "--untracked-files=normal",
		"--ignore-submodules=all"}
	if len(rels) > 0 {
		args = append(args, "--")
		for _, r := range rels {
			args = append(args, ":(literal)"+filepath.ToSlash(r))
		}
	}
	out, truncated, err := git(ctx, dir, g.args, maxStatusBytes, args...)
	if err != nil {
		return nil, err
	}
	if truncated {
		return nil, errors.New("status output over 32 MB")
	}
	return ParseIgnoredDirs(out)
}

// replan recomputes the checkout's watches from scratch: ignored dirs
// from git, then a walk within the budget. Over budget, or out of
// inotify watches, the checkout falls back to polling. A failed plan
// (checkout missing, git failing) keeps the current watches.
func (c *Collector) replan(ctx context.Context, co *checkout, s *watchSet) {
	if s.mode != "" {
		return
	}
	s.pending() // a full plan covers them
	ctx, cancel := context.WithTimeout(ctx, pollTimeout)
	defer cancel()
	g, err := readGuard(ctx, co.path)
	if err != nil {
		return
	}
	if s.gitdir == "" {
		if out, _, err := git(ctx, co.path, g.args, 1<<16, "rev-parse", "--absolute-git-dir", "--git-common-dir"); err == nil {
			lines := strings.Split(strings.TrimSpace(string(out)), "\n")
			s.w.mu.Lock()
			s.gitdir = filepath.Clean(lines[0])
			if len(lines) > 1 {
				common := lines[1]
				if !filepath.IsAbs(common) {
					common = filepath.Join(co.path, common)
				}
				s.common = filepath.Clean(common)
			}
			s.w.mu.Unlock()
		}
	}
	ignored, err := ignoredDirs(ctx, co.path, g, nil)
	if err != nil {
		return
	}
	var gitDirs []string
	for _, d := range []string{s.gitdir, filepath.Join(s.gitdir, "logs")} {
		if fi, err := os.Lstat(d); s.gitdir != "" && err == nil && fi.IsDir() {
			gitDirs = append(gitDirs, d)
		}
	}
	gitDirs = append(gitDirs, refDirs(ctx, s.common, s.gitdir)...)
	plan, ok, err := PlanWatchesContext(ctx, co.path, ignored, s.free()+len(s.all())-len(gitDirs))
	if err != nil {
		return
	}
	if !ok {
		s.fallback(modeLimit)
		return
	}
	want := map[string]bool{}
	for _, d := range append(plan.Dirs, gitDirs...) {
		want[d] = true
	}
	// Reconciled by identity too: a directory replaced while its events
	// were lost (overflow) or discarded (pending above) is watched afresh.
	stale := s.replaced()
	for _, d := range s.all() {
		if !want[d] {
			stale = append(stale, d)
		}
	}
	s.drop(stale)
	for _, d := range append(plan.Dirs, gitDirs...) {
		if ctx.Err() != nil {
			return // closing: the next replan finishes the work
		}
		if err := s.add(d); limitError(err) {
			s.fallback(modeLimit)
			return
		}
	}
}

// refDirs lists the common git dir (packed-refs) and every directory of
// its refs/ (inotify watches only direct children: refs/remotes/origin
// needs its own watch). Symlinks are not followed.
func refDirs(ctx context.Context, common, gitdir string) []string {
	if common == "" {
		return nil
	}
	var out []string
	if common != gitdir {
		out = append(out, common)
	}
	_ = filepath.WalkDir(filepath.Join(common, "refs"), func(p string, e os.DirEntry, err error) error {
		if err != nil || ctx.Err() != nil {
			return filepath.SkipDir
		}
		if e.IsDir() {
			out = append(out, p)
		}
		return nil
	})
	return out
}

// update applies the events of a burst before its poll: watches of
// removed or renamed directories are dropped, new directories are walked
// and watched (minus what git ignores and nested repositories). Anything
// written into a new directory before its watch existed is seen by the
// poll that follows.
func (c *Collector) update(ctx context.Context, co *checkout, s *watchSet) {
	created, gone := s.pending()
	if s.mode != "" {
		return
	}
	if len(gone) > 0 {
		s.drop(s.under(gone...))
	}
	sort.Strings(created)
	var dirs, rels []string
	for _, d := range created {
		if len(dirs) > 0 && inside(d, dirs[len(dirs)-1]) {
			continue // the walk of its parent covers it
		}
		fi, err := os.Lstat(d)
		if err != nil || !fi.IsDir() {
			continue
		}
		if _, err := os.Lstat(filepath.Join(d, ".git")); err == nil {
			continue // a nested repository
		}
		rel, err := filepath.Rel(co.path, d)
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		dirs, rels = append(dirs, d), append(rels, rel)
	}
	if len(dirs) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, pollTimeout)
	defer cancel()
	g, err := readGuard(ctx, co.path)
	if err != nil {
		return
	}
	ignored, err := ignoredDirs(ctx, co.path, g, rels)
	if err != nil {
		return // the next rescan watches them
	}
	for i, d := range dirs {
		var sub []string
		skip := false
		for _, ig := range ignored {
			ig = filepath.FromSlash(ig)
			if inside(rels[i], ig) {
				skip = true
				break
			}
			if r, ok := strings.CutPrefix(ig, rels[i]+string(filepath.Separator)); ok {
				sub = append(sub, r)
			}
		}
		if skip {
			continue
		}
		plan, ok, err := PlanWatchesContext(ctx, d, sub, s.free()+len(s.under(d)))
		if err != nil {
			continue
		}
		if !ok {
			s.fallback(modeLimit)
			return
		}
		for _, p := range plan.Dirs {
			if ctx.Err() != nil {
				return
			}
			if err := s.add(p); limitError(err) {
				s.fallback(modeLimit)
				return
			}
		}
	}
}
