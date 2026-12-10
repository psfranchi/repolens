package gitsrc

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/psfranchi/repolens/internal/model"
)

// Timeouts and cadence of the collector.
const (
	pollTimeout  = 5 * time.Second
	diffTimeout  = 10 * time.Second
	listEvery    = 5 // worktree list runs every listEvery poll intervals
	headFormat   = "--format=%H%x00%an%x00%at%x00%P%x00%s"
	missingError = "worktree missing"
)

// Collector polls repositories and sends model.Update values for every
// checkout that changed. Each checkout is polled by its own goroutine, which
// owns its tracker: polls of one checkout never overlap.
type Collector struct {
	repos    []Repo
	interval time.Duration
	send     func(context.Context, any)

	mu      sync.Mutex
	live    map[string]liveCheckout // worktree ID → where and how to run git
	regs    map[string]int          // WorktreeID → registrations seen
	vers    map[verKey]verRec       // latest version of every path seen dirty
	initial map[string][]*checkout  // repo name → checkouts scanned by Initial

	cancel context.CancelFunc
	wg     sync.WaitGroup
}

type verKey struct{ worktree, path string }

// verRec is the latest version of a path, with the fingerprint its lazy
// diffs must match.
type verRec struct {
	seq   int
	ended bool // committed or resolved: no live comparison is left
	fp    Fingerprint
}

// checkout is one polled worktree.
type checkout struct {
	key   string // WorktreeID of its path; the tracker's ID adds the registration
	tr    *tracker
	path  string
	work  workCache
	polls int
}

// liveCheckout is what LoadDiff needs to run git in a checkout. It holds no
// guard: LoadDiff reads the checkout's config again before every diff.
type liveCheckout struct {
	path string
}

// New returns a collector for repos that polls every interval and hands
// updates to send. send must return once its context is done (or, like
// tea.Program.Send, once the consumer is gone): removal and Close wait for
// it.
func New(repos []Repo, interval time.Duration, send func(context.Context, any)) *Collector {
	return &Collector{
		repos: repos, interval: interval, send: send,
		live: map[string]liveCheckout{}, regs: map[string]int{}, vers: map[verKey]verRec{}, initial: map[string][]*checkout{},
	}
}

// Initial lists every repository's worktrees and polls each once,
// synchronously, so the UI starts with a complete picture.
func (c *Collector) Initial(ctx context.Context) ([]model.Update, error) {
	var out []model.Update
	for _, r := range c.repos {
		wts, err := r.Worktrees(ctx)
		if err != nil {
			return nil, fmt.Errorf("%s: %v", r.Name, err)
		}
		for _, w := range wts {
			co := c.add(w)
			u := c.poll(ctx, co)
			co.tr.worthSending(u)
			out = append(out, u)
			c.initial[r.Name] = append(c.initial[r.Name], co)
		}
	}
	return out, nil
}

// Start polls in the background until ctx is cancelled or Close is called.
func (c *Collector) Start(ctx context.Context) {
	ctx, c.cancel = context.WithCancel(ctx)
	for _, r := range c.repos {
		c.wg.Add(1)
		go c.projectLoop(ctx, r, c.initial[r.Name])
	}
	c.initial = nil
}

// Close stops polling and waits for every goroutine to return.
func (c *Collector) Close() {
	if c.cancel != nil {
		c.cancel()
	}
	c.wg.Wait()
}

// add registers a checkout. A path registered again (a worktree removed and
// re-added) gets a new ID: its history, version IDs and review markers start
// afresh instead of colliding with the old ones still in the model.
func (c *Collector) add(w model.Worktree) *checkout {
	key := w.ID
	c.mu.Lock()
	c.regs[key]++
	if n := c.regs[key]; n > 1 {
		w.ID = fmt.Sprintf("%s\x00%d", key, n)
	}
	c.mu.Unlock()
	return &checkout{key: key, tr: newTracker(w), path: w.Path}
}

func (c *Collector) forget(id string) {
	c.mu.Lock()
	delete(c.live, id)
	for k := range c.vers {
		if k.worktree == id {
			delete(c.vers, k)
		}
	}
	c.mu.Unlock()
}

// projectLoop runs one worktree loop per checkout and re-lists worktrees
// every few intervals, starting loops for new checkouts and reporting
// removed ones once their loop has stopped.
func (c *Collector) projectLoop(ctx context.Context, r Repo, initial []*checkout) {
	defer c.wg.Done()
	type running struct {
		id   string // the checkout's worktree ID
		stop context.CancelFunc
		done chan struct{}
	}
	loops := map[string]running{} // by WorktreeID of the path
	start := func(co *checkout, polled bool) {
		lctx, stop := context.WithCancel(ctx)
		done := make(chan struct{})
		loops[co.key] = running{co.tr.ident.ID, stop, done}
		c.wg.Add(1)
		go func() {
			defer close(done)
			c.worktreeLoop(lctx, co, polled)
		}()
	}
	for _, co := range initial {
		start(co, true)
	}
	tick := time.NewTicker(c.interval * listEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		wts, err := r.Worktrees(ctx)
		if err != nil || ctx.Err() != nil {
			continue // each checkout reports its own errors
		}
		seen := map[string]bool{}
		for _, w := range wts {
			seen[w.ID] = true
			if _, ok := loops[w.ID]; !ok {
				start(c.add(w), false)
			}
		}
		for key, l := range loops {
			if seen[key] {
				continue
			}
			l.stop()
			<-l.done // its last update must not follow the removal
			delete(loops, key)
			c.forget(l.id)
			if ctx.Err() == nil {
				c.send(ctx, model.Update{Worktree: model.Worktree{ID: l.id}, Removed: true})
			}
		}
	}
}

// worktreeLoop polls one checkout every interval and sends what changed.
func (c *Collector) worktreeLoop(ctx context.Context, co *checkout, polled bool) {
	defer c.wg.Done()
	tick := time.NewTicker(c.interval)
	defer tick.Stop()
	for {
		if !polled {
			u := c.poll(ctx, co)
			if ctx.Err() != nil {
				return
			}
			if co.tr.worthSending(u) {
				c.send(ctx, u)
			}
		}
		polled = false
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// poll reads the checkout's status (and the new HEAD commit when it moved)
// and reconciles it. Failures keep the last status, marked stale.
func (c *Collector) poll(ctx context.Context, co *checkout) model.Update {
	began := time.Now()
	ctx, cancel := context.WithTimeout(ctx, pollTimeout)
	defer cancel()
	u, err := c.scan(ctx, co)
	if err != nil {
		u = co.tr.fail(err.Error(), time.Now())
	}
	u.Worktree.RefreshTook = time.Since(began)
	return u
}

func (c *Collector) scan(ctx context.Context, co *checkout) (model.Update, error) {
	if st, err := os.Stat(co.path); err != nil || !st.IsDir() {
		return model.Update{}, errors.New(missingError)
	}
	// The guard is read on every poll: see guard.
	g, err := readGuard(ctx, co.path)
	if err != nil {
		return model.Update{}, err
	}
	co.tr.ident.HelpersDisabled = g.disabled
	c.mu.Lock()
	c.live[co.tr.ident.ID] = liveCheckout{path: co.path}
	c.mu.Unlock()
	// Dirty submodules are not inspected: that would run git inside them,
	// under configuration this guard has not read.
	out, truncated, err := git(ctx, co.path, g.args, maxStatusBytes, "status", "--porcelain=v2", "-z", "--branch",
		"--untracked-files=all", "--ignore-submodules=dirty")
	if err != nil {
		return model.Update{}, err
	}
	if truncated {
		return model.Update{}, errors.New("status output over 32 MB")
	}
	snap, err := ParseStatus(out)
	if err != nil {
		return model.Update{}, err
	}
	var head *HeadInfo
	if co.tr.started && !snap.Unborn && snap.OID != co.tr.snap.OID {
		if head, err = headInfo(ctx, co.path, g.args, snap.OID, co.tr.snap); err != nil {
			return model.Update{}, err
		}
	}
	fp := co.fingerprints(snap)
	u := reconcile(co.tr, snap, fp, head, time.Now())
	c.mu.Lock()
	for _, e := range u.Events {
		if v := e.Version; v != nil {
			ended := v.State == model.Committed || v.State == model.Resolved
			c.vers[verKey{v.Worktree, v.Path}] = verRec{seq: v.Seq, ended: ended, fp: fp[v.Path]}
		}
	}
	c.mu.Unlock()
	return u, nil
}

// fingerprints identifies every path in the snapshot, hashing the working
// content of paths whose metadata changed.
func (co *checkout) fingerprints(s Snapshot) map[string]Fingerprint {
	es := s.entries()
	paths := make([]string, len(es))
	for i, e := range es {
		paths[i] = e.Path
	}
	co.polls++
	var ids map[string]string
	ids, co.work = workIDs(co.path, paths, co.work, co.polls%rehashEvery == 0)
	fp := make(map[string]Fingerprint, len(es))
	for _, e := range es {
		fp[e.Path] = fingerprint(e, s, ids[e.Path])
	}
	return fp
}

// Commit path lists are capped; a longer one fails the scan (stale) rather
// than being parsed partially.
var maxListBytes = maxStatusBytes

// maxRangeCommits bounds how many commits of one observed range are searched
// to attribute committed paths; paths changed only in older ones resolve.
const maxRangeCommits = 1000

// headInfo describes the commit HEAD moved to, how far it is ahead of the
// previous HEAD and, across the commits in between, which commit last
// changed each path.
func headInfo(ctx context.Context, dir string, guard []string, oid string, prev Snapshot) (*HeadInfo, error) {
	out, truncated, err := git(ctx, dir, guard, 1<<20, "log", "-1", "-z", headFormat, oid)
	if err != nil {
		return nil, err
	}
	if truncated {
		return nil, errors.New("log: commit metadata over 1 MB")
	}
	f := strings.SplitN(strings.TrimRight(string(out), "\x00\n"), "\x00", 5)
	if len(f) != 5 {
		return nil, fmt.Errorf("log: unexpected output %q", out)
	}
	secs, _ := strconv.ParseInt(f[2], 10, 64)
	h := &HeadInfo{OID: f[0], Author: f[1], Time: time.Unix(secs, 0), Parents: strings.Fields(f[3]), Subject: f[4]}
	out, truncated, err = git(ctx, dir, guard, maxListBytes, "diff-tree", "--root", "--no-commit-id", "-r", "-z", "--name-only", "--diff-merges=first-parent", oid)
	if err != nil {
		return nil, err
	}
	if truncated {
		return nil, errors.New("diff-tree: commit file list over the limit")
	}
	for _, p := range strings.Split(strings.TrimRight(string(out), "\x00"), "\x00") {
		if p != "" {
			h.Files = append(h.Files, p)
		}
	}
	rng := oid
	switch {
	case prev.Unborn:
		h.Ahead, err = countCommits(ctx, dir, guard, oid)
	case len(h.Parents) > 0 && h.Parents[0] == prev.OID:
		h.Ahead = 1
	default:
		_, _, aerr := git(ctx, dir, guard, 1<<10, "merge-base", "--is-ancestor", prev.OID, oid)
		switch {
		case aerr == nil:
			rng = prev.OID + ".." + oid
			h.Ahead, err = countCommits(ctx, dir, guard, rng)
		case exitCode(aerr) == 1: // not an ancestor: reset, rebase or another branch
		default:
			err = aerr
		}
	}
	if err != nil || h.Ahead <= 1 {
		return h, err
	}
	h.Changed, err = changedIn(ctx, dir, guard, rng)
	return h, err
}

// changedIn maps each path changed in the range's newest maxRangeCommits
// commits to the newest commit that changed it.
func changedIn(ctx context.Context, dir string, guard []string, rng string) (map[string]string, error) {
	out, truncated, err := git(ctx, dir, guard, maxListBytes, "log", "-z", "--name-only", "--format=%x01%H",
		"--diff-merges=first-parent", fmt.Sprintf("--max-count=%d", maxRangeCommits), rng)
	if err != nil {
		return nil, err
	}
	if truncated {
		return nil, errors.New("log: commit file lists over the limit")
	}
	changed := map[string]string{}
	sha := ""
	for _, f := range strings.Split(string(out), "\x00") {
		if c, ok := strings.CutPrefix(f, "\x01"); ok {
			sha = c
			continue
		}
		// The first path after a commit header starts with a newline.
		if f = strings.TrimPrefix(f, "\n"); f == "" || sha == "" {
			continue
		}
		if _, seen := changed[f]; !seen {
			changed[f] = sha
		}
	}
	return changed, nil
}

func countCommits(ctx context.Context, dir string, guard []string, rng string) (int, error) {
	out, _, err := git(ctx, dir, guard, 1<<10, "rev-list", "--count", rng)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(string(out)))
}

// Reasons a live preview cannot be shown.
const (
	supersededReason    = "superseded by a newer version; snapshots arrive in M3"
	endedReason         = "no longer changed (committed or discarded); snapshots arrive in M3"
	changedWhileLoading = "changed while loading; reopen"
)

// LoadDiff loads one lazy diff. Only the latest, still dirty version of a
// path can be shown, and only while git's output still matches its
// fingerprint: the working tree or index may have moved on since the poll.
func (c *Collector) LoadDiff(ctx context.Context, req model.DiffRequest) model.Diff {
	c.mu.Lock()
	lc, ok := c.live[req.Worktree]
	rec := c.vers[verKey{req.Worktree, req.Path}]
	c.mu.Unlock()
	if !ok {
		return model.Diff{Unavailable: "worktree no longer monitored"}
	}
	if req.Side != model.SideCommit {
		switch {
		case req.VersionSeq < rec.seq:
			return model.Diff{Unavailable: supersededReason}
		case rec.ended || rec.seq == 0:
			return model.Diff{Unavailable: endedReason}
		}
	}
	ctx, cancel := context.WithTimeout(ctx, diffTimeout)
	defer cancel()
	lit := ":(literal)" + req.Path
	var args []string
	switch req.Side {
	case model.SideUnstaged:
		args = []string{"diff", "--no-color", "--no-ext-diff", "--no-textconv", "--submodule=short", "--ignore-submodules=dirty", "--", lit}
	case model.SideStaged:
		args = []string{"diff", "--cached", "-M", "--no-color", "--no-ext-diff", "--no-textconv", "--submodule=short", "--", lit}
		if req.OrigPath != "" {
			args = append(args, ":(literal)"+req.OrigPath)
		}
	case model.SideUntracked:
		// "./": a file named "-" would otherwise be read as stdin.
		args = []string{"diff", "--no-index", "--no-color", "--no-ext-diff", "--no-textconv", "--submodule=short", "--", "/dev/null", "./" + req.Path}
	case model.SideCommit:
		args = []string{"show", "--format=", "--no-color", "--no-ext-diff", "--no-textconv", "--submodule=short", "--diff-merges=first-parent", req.Commit, "--", lit}
	}
	// The guard is read again: the checkout's config may have changed, or
	// become active, since the last poll.
	g, err := readGuard(ctx, lc.path)
	if err != nil {
		return model.Diff{Unavailable: "diff failed: " + err.Error()}
	}
	out, truncated, err := git(ctx, lc.path, g.args, maxDiffBytes, args...)
	if err != nil && !(req.Side == model.SideUntracked && exitCode(err) == 1) {
		return model.Diff{Unavailable: "diff failed: " + err.Error()}
	}
	if req.Side != model.SideCommit && !c.stillMatches(lc.path, req, rec, out) {
		return model.Diff{Unavailable: changedWhileLoading}
	}
	d := ClassifyDiff(out, truncated, 0)
	if d.Unavailable != "" {
		d.Size = fileSize(ctx, lc.path, g.args, req)
	}
	return d
}

// stillMatches reports whether a diff git produced belongs to the version
// rec: the version is still the latest and dirty, the working file still
// has the content it had, and the blobs git compared are the ones polled.
func (c *Collector) stillMatches(dir string, req model.DiffRequest, rec verRec, out []byte) bool {
	c.mu.Lock()
	now := c.vers[verKey{req.Worktree, req.Path}]
	c.mu.Unlock()
	if now.seq != rec.seq || now.ended {
		return false
	}
	from, to := diffBlobs(out)
	switch req.Side {
	case model.SideStaged:
		return len(out) > 0 && oidMatches(from, rec.fp.HeadOID) && oidMatches(to, rec.fp.IndexOID)
	case model.SideUnstaged:
		return len(out) > 0 && oidMatches(from, rec.fp.IndexOID) && workIDOf(dir, req.Path) == rec.fp.Work
	default: // untracked
		return workIDOf(dir, req.Path) == rec.fp.Work
	}
}

// diffBlobs returns the abbreviated blob names of a single-file diff's
// "index <from>..<to>" line, empty when there is none (pure renames, mode
// changes) or it names several parents (conflicts).
func diffBlobs(out []byte) (from, to string) {
	for _, line := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(line, "@@") {
			break
		}
		rest, ok := strings.CutPrefix(line, "index ")
		if !ok {
			continue
		}
		rest, _, _ = strings.Cut(rest, " ")
		from, to, ok = strings.Cut(rest, "..")
		if !ok || strings.Contains(from, ",") {
			return "", ""
		}
		return from, to
	}
	return "", ""
}

// oidMatches reports whether an abbreviated blob name from a diff names
// full; either being unknown counts as a match.
func oidMatches(abbrev, full string) bool {
	return abbrev == "" || full == "" || strings.HasPrefix(full, abbrev)
}

// fileSize is the size reported with an unavailable preview: the working
// file, or the blob in the commit.
func fileSize(ctx context.Context, dir string, guard []string, req model.DiffRequest) int64 {
	if req.Side == model.SideCommit {
		out, _, err := git(ctx, dir, guard, 1<<10, "cat-file", "-s", req.Commit+":"+req.Path)
		if err != nil {
			return 0
		}
		n, _ := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
		return n
	}
	if fi, err := os.Lstat(filepath.Join(dir, req.Path)); err == nil {
		return fi.Size()
	}
	return 0
}
