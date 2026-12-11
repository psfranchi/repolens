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
	"github.com/psfranchi/repolens/internal/snapshot"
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
	opt      Options
	journal  Journal
	policy   snapshot.Policy

	mu      sync.Mutex
	live    map[string]liveCheckout // worktree ID → where and how to run git
	vers    map[verKey]verRec       // latest version of every path seen dirty
	initial map[string][]*checkout  // repo name → checkouts scanned by Initial
	started bool                    // Start was called: notices go out directly
	notices []model.Notice          // raised before Start

	watch     *watcher        // nil: every checkout polls every interval
	unwatched string          // label of polling checkouts when the watcher could not start
	polled    func(id string) // tests: called after every poll

	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// Options configure what a collector records.
type Options struct {
	// Journal persists observations; nil records nothing.
	Journal Journal
	// Clock returns the current time; nil means time.Now.
	Clock func() time.Time
	// Snapshots decides which content is stored; zero means the defaults.
	Snapshots snapshot.Config
	// Watch turns on filesystem-event wakeups; zero polls every interval.
	Watch WatchOptions
	// Allow vets a checkout found while running (a worktree added later);
	// an error refuses it with a notice. Nil allows all. The command
	// refuses a checkout that contains the data directory.
	Allow func(path string) error
	// TempDir holds the short-lived files of frozen diffs (stored snapshot
	// bytes); main sets the data directory. Empty means os.TempDir.
	TempDir string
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
	key       string // WorktreeID of its path; the tracker's ID adds the generation
	tr        *tracker
	path      string
	repo      Repo
	work      workCache
	polls     int
	record    bool          // enrolled: polls are written to the journal
	first     bool          // first enrollment: list recent commits at the first poll
	lastWake  time.Time     // last poll or heartbeat, for suspend detection
	cadence   time.Duration // how often the loop wakes at least, as it runs now
	lastBeat  time.Time     // last heartbeat recorded
	writeFail bool          // the last write failed (one notice per failure streak)
	pending   []Batch       // polls not yet written, oldest first (see persist)
	watchMode string        // shown when the checkout polls although watching is on
	watched   bool          // refreshed on filesystem events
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
	return NewWith(repos, interval, send, Options{})
}

// NewWith is New with options: a journal recording history, a clock.
func NewWith(repos []Repo, interval time.Duration, send func(context.Context, any), opt Options) *Collector {
	c := &Collector{
		repos: repos, interval: interval, send: send, opt: opt, journal: opt.Journal,
		live: map[string]liveCheckout{}, vers: map[verKey]verRec{}, initial: map[string][]*checkout{},
	}
	if c.journal == nil {
		c.journal = &nopJournal{}
	}
	if c.opt.Clock == nil {
		c.opt.Clock = time.Now
	}
	if c.opt.Snapshots.Snapshots.MaxFileBytes == 0 && c.opt.Snapshots.Snapshots.Exclude == nil {
		c.opt.Snapshots = snapshot.Defaults()
	}
	c.policy = c.opt.Snapshots.Policy()
	return c
}

func (c *Collector) now() time.Time { return c.opt.Clock() }

// notify shows a notice in the UI: directly once polling runs, otherwise
// when Start is called.
func (c *Collector) notify(ctx context.Context, text string) {
	c.mu.Lock()
	if !c.started {
		c.notices = append(c.notices, model.Notice{Text: text})
		c.mu.Unlock()
		return
	}
	c.mu.Unlock()
	c.send(ctx, model.Notice{Text: text})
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
			co := c.add(ctx, r, w)
			u := c.poll(ctx, co)
			co.tr.worthSending(u)
			out = append(out, u)
			c.initial[r.Name] = append(c.initial[r.Name], co)
		}
	}
	return out, nil
}

// PollNow polls every checkout Initial found once more, synchronously,
// and returns their updates. It is for tests and one-shot use, before
// Start.
func (c *Collector) PollNow(ctx context.Context) []model.Update {
	var out []model.Update
	for _, r := range c.repos {
		for _, co := range c.initial[r.Name] {
			out = append(out, c.poll(ctx, co))
		}
	}
	return out
}

// Start polls in the background until ctx is cancelled or Close is called.
// With watching on, checkouts are polled when their files change.
func (c *Collector) Start(ctx context.Context) {
	ctx, c.cancel = context.WithCancel(ctx)
	if c.opt.Watch.Enabled {
		w, err := newWatcher(c.opt.Watch)
		if err != nil {
			c.unwatched = unwatchedMode(err)
		} else {
			c.watch = w
			c.wg.Add(1)
			go func() {
				defer c.wg.Done()
				w.run(ctx)
			}()
		}
	}
	c.mu.Lock()
	c.started = true
	notices := c.notices
	c.notices = nil
	c.mu.Unlock()
	if len(notices) > 0 {
		c.wg.Add(1)
		go func() {
			defer c.wg.Done()
			for _, n := range notices {
				c.send(ctx, n)
			}
		}()
	}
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
	if c.watch != nil {
		c.watch.src.Close()
	}
}

// add enrolls a checkout with the journal and rehydrates its tracker. A
// path enrolled again after its checkout was removed gets a new generation
// and ID: its history, version IDs and review markers start afresh instead
// of colliding with the old ones. If the journal fails, the checkout is
// monitored without history.
func (c *Collector) add(ctx context.Context, r Repo, w model.Worktree) *checkout {
	co := &checkout{key: w.ID, path: w.Path, repo: r}
	res, err := c.journal.Enroll(ctx, r, w)
	if err != nil {
		c.notify(ctx, fmt.Sprintf("history not saved for %s: %v", w.Path, err))
		// An ID of its own: this tracker's versions start at v1 again and
		// must not collide with the durable generation's restored ones.
		tmp := w
		tmp.ID = w.ID + unsavedSuffix
		res, _ = (&nopJournal{}).Enroll(ctx, r, tmp)
	} else {
		_, nop := c.journal.(*nopJournal)
		co.record = !nop
	}
	co.first = res.First
	co.tr = newTracker(w, res)
	if !res.First {
		co.work = workCache{}
		c.mu.Lock()
		for _, p := range res.Paths {
			if p.Work == "" && p.Stat != "" {
				co.work[p.Path] = workEntry{stat: p.Stat, id: statID(p.Stat)}
			}
			if v, ok := res.Latest[p.Path]; ok {
				c.vers[verKey{co.tr.ident.ID, p.Path}] = verRec{seq: v.Seq, fp: p.fingerprint()}
			}
		}
		c.mu.Unlock()
	}
	return co
}

// unsavedSuffix marks the ID of a checkout monitored without history
// because its enrollment failed.
const unsavedSuffix = "\x00unsaved"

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
	refused := map[string]bool{}  // checkouts Allow refused, by WorktreeID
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
			if _, ok := loops[w.ID]; ok || refused[w.ID] {
				continue
			}
			if c.opt.Allow != nil {
				if err := c.opt.Allow(w.Path); err != nil {
					refused[w.ID] = true
					c.notify(ctx, fmt.Sprintf("not monitoring %s: %v", w.Path, err))
					continue
				}
			}
			w.New = true // appeared while the repository was monitored
			start(c.add(ctx, r, w), false)
		}
		for key := range refused {
			if !seen[key] {
				delete(refused, key) // checked again if it comes back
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
			if strings.HasSuffix(l.id, unsavedSuffix) {
				// never enrolled: nothing to retire
			} else if err := c.journal.Retire(ctx, l.id); err != nil && ctx.Err() == nil {
				c.notify(ctx, "history: "+err.Error())
			}
			if ctx.Err() == nil {
				c.send(ctx, model.Update{Worktree: model.Worktree{ID: l.id}, Removed: true})
			}
		}
	}
}

// worktreeLoop polls one checkout and sends what changed: every interval,
// or, with watching, after a burst of filesystem events settles and at
// every safety rescan (which also replans the watches).
func (c *Collector) worktreeLoop(ctx context.Context, co *checkout, polled bool) {
	defer c.wg.Done()
	co.watchMode = c.unwatched
	var s *watchSet
	if c.watch != nil {
		s = c.watch.join(co.path)
		defer s.leave()
		c.replan(ctx, co, s)
		co.watchMode = s.mode
		co.watched = s.mode == ""
		polled = false // catch what changed before the watches existed
	}
	tick := time.NewTicker(c.interval)
	defer tick.Stop()
	var rescan, beat <-chan time.Time
	if s != nil {
		r := time.NewTicker(c.watch.rescan)
		defer r.Stop()
		b := time.NewTicker(heartbeatEvery)
		defer b.Stop()
		rescan, beat = r.C, b.C
	}
	for {
		co.cadence = c.cadenceOf(s)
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
		var tickC, rescanC <-chan time.Time
		var wake, lost chan struct{}
		if s == nil || s.mode != "" {
			tickC = tick.C
		} else {
			rescanC, wake, lost = rescan, s.wake, s.rescan
		}
		select {
		case <-ctx.Done():
			return
		case <-tickC:
		case <-beat:
			polled = !c.beat(ctx, co, c.now())
		case <-rescanC:
			c.replan(ctx, co, s)
		case <-lost:
			c.replan(ctx, co, s)
		case <-wake:
			if polled = !s.settle(ctx); !polled {
				c.update(ctx, co, s)
			}
		}
		if s != nil {
			co.watchMode = s.mode
			co.watched = s.mode == ""
		}
	}
}

// cadenceOf is how often a checkout's loop wakes at least: the poll
// interval, or with working watches the rescan (and heartbeat) period.
func (c *Collector) cadenceOf(s *watchSet) time.Duration {
	if s == nil || s.mode != "" {
		return c.interval
	}
	return max(c.interval, min(c.watch.rescan, heartbeatEvery))
}

// suspended reports whether the loop slept far longer than its cadence
// since it last woke (the machine was suspended).
func (c *Collector) suspended(co *checkout, now time.Time) bool {
	cadence := co.cadence
	if cadence == 0 {
		cadence = c.interval
	}
	return !co.lastWake.IsZero() && elapsed(co.lastWake, now) > max(suspendAfter, 4*cadence)
}

// elapsed is the longer of the monotonic and the wall-clock time between
// two readings: Linux's monotonic clock stops while suspended.
func elapsed(from, to time.Time) time.Duration {
	return max(to.Sub(from), to.Round(0).Sub(from.Round(0)))
}

// beat records a heartbeat, unless the loop slept through a suspend: then
// the gap must be reconciled first, so it asks for a poll instead.
func (c *Collector) beat(ctx context.Context, co *checkout, now time.Time) (poll bool) {
	if c.suspended(co, now) {
		return true
	}
	co.lastWake = now
	wctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	c.heartbeat(wctx, co, now)
	return false
}

// poll reads the checkout's status (and the new HEAD commit when it moved)
// and reconciles it. Failures keep the last status, marked stale.
//
// What the poll observed is written to the journal before the update is
// returned (and so before the UI sees it); a failed write still returns
// the update, with a notice.
func (c *Collector) poll(ctx context.Context, co *checkout) model.Update {
	began := c.now()
	if c.suspended(co, began) {
		co.tr.gap(wasSuspended, co.lastWake, began)
	}
	co.lastWake = began
	pctx, cancel := context.WithTimeout(ctx, pollTimeout)
	u, err := c.scan(pctx, co, began)
	cancel()
	if err != nil {
		u = co.tr.fail(err.Error(), began)
	}
	c.persist(ctx, co, &u, began)
	u.Worktree.RefreshTook = c.now().Sub(began)
	u.Worktree.WatchMode = co.watchMode
	u.Worktree.Watched = co.watched
	if c.polled != nil {
		c.polled(co.tr.ident.ID)
	}
	return u
}

// writeTimeout bounds one history write.
const writeTimeout = 10 * time.Second

// maxPending bounds the polls kept for a retry while writes fail; past it
// the oldest are dropped (and history has a hole the notice reports).
const maxPending = 512

// persist writes the tracker's record of the last poll, and a heartbeat
// when one is due. The tracker has already moved on, so a batch that fails
// to write is kept (immutable, in order) and written before the next
// poll's: a transient failure delays history instead of losing it. An
// error after the batch committed (ErrRecorded) is reported, not retried.
func (c *Collector) persist(ctx context.Context, co *checkout, u *model.Update, now time.Time) {
	if !co.record {
		return
	}
	wctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	rec := co.tr.rec
	co.tr.rec = pollRecord{}
	if !rec.empty() {
		co.pending = append(co.pending, c.batch(co, rec, now))
		if n := len(co.pending) - maxPending; n > 0 {
			co.pending = co.pending[n:]
			c.notify(ctx, fmt.Sprintf("history not saved: %d polls dropped", n))
		}
	}
	for len(co.pending) > 0 {
		err := c.journal.Record(wctx, co.pending[0])
		if err != nil && !errors.Is(err, ErrRecorded) {
			if !co.writeFail && ctx.Err() == nil {
				co.writeFail = true
				c.notify(ctx, "history not saved: "+err.Error())
			}
			break
		}
		co.pending[0] = Batch{}
		co.pending = co.pending[1:]
		co.writeFail = false
		co.lastBeat = now // a write proves the stretch as well as a heartbeat
		if err != nil {
			c.notify(ctx, "history saved, but: "+strings.TrimPrefix(err.Error(), ErrRecorded.Error()+": "))
		}
	}
	c.heartbeat(wctx, co, now)
}

// heartbeat records that the checkout is still monitored, when one is due.
func (c *Collector) heartbeat(ctx context.Context, co *checkout, now time.Time) {
	if !co.record {
		return
	}
	if co.lastBeat.IsZero() {
		co.lastBeat = now
	}
	if now.Sub(co.lastBeat) >= heartbeatEvery {
		if err := c.journal.Heartbeat(ctx, co.tr.ident.ID); err == nil {
			co.lastBeat = now
		}
	}
}

// batch turns a poll record into a journal batch. Content identities of
// excluded paths are not persisted.
func (c *Collector) batch(co *checkout, rec pollRecord, now time.Time) Batch {
	b := Batch{Worktree: co.tr.ident.ID, At: now, Since: rec.since, Gone: rec.gone, Versions: rec.versions,
		Observations: rec.obs, Commits: rec.commits}
	if rec.head {
		s := co.tr.snap
		b.Head = &HeadState{OID: s.OID, Branch: s.Branch, Detached: s.Detached, Unborn: s.Unborn}
	}
	latest := map[string]string{}
	for _, v := range rec.versions {
		if v.New {
			latest[v.Version.Path] = v.Version.ID
		}
	}
	for _, p := range rec.paths {
		fp := co.tr.fp[p]
		ps := PathState{FileStatus: model.FileStatus{Path: p, OrigPath: fp.OrigPath, X: fp.X, Y: fp.Y,
			Untracked: fp.X == '?'}, AlsoUntracked: fp.AlsoUntracked, HeadOID: fp.HeadOID, IndexOID: fp.IndexOID,
			Stat: co.work[p].stat, Work: fp.Work, Seq: co.tr.seq[p], Latest: latest[p]}
		ps.Conflict = isConflict(fp.X, fp.Y)
		if c.excluded(p) || strings.HasPrefix(ps.Work, statPrefix) {
			ps.Work = ""
		}
		b.Paths = append(b.Paths, ps)
	}
	return b
}

// isConflict reports whether porcelain letters name an unmerged path.
func isConflict(x, y byte) bool {
	return x == 'U' || y == 'U' || (x == 'A' && y == 'A') || (x == 'D' && y == 'D')
}

func (c *Collector) scan(ctx context.Context, co *checkout, now time.Time) (model.Update, error) {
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
	var back []CommitInfo
	if co.first && co.record && !co.tr.started && !snap.Unborn {
		if back, err = backfill(ctx, co.path, g.args, c.opt.Snapshots.BackfillCommits, co.otherHeads(ctx)); err != nil {
			return model.Update{}, err
		}
	}
	fp := co.fingerprints(snap)
	u := reconcile(co.tr, snap, fp, head, now)
	co.tr.backfill(&u, back)
	if co.record {
		c.capture(ctx, co, g.args, &u)
	}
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

// otherHeads lists the HEADs of the repository's other worktrees when co
// is a linked worktree: their history is the main checkout's (or theirs) to
// list, not this one's. A listing failure leaves nothing out.
func (co *checkout) otherHeads(ctx context.Context) []string {
	if !co.tr.ident.Linked {
		return nil
	}
	entries, err := co.repo.list(ctx)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if e.HEAD != "" && filepath.Clean(e.Path) != filepath.Clean(co.path) {
			out = append(out, e.HEAD)
		}
	}
	return out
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

// Reasons a live preview cannot be shown.
const (
	endedReason         = "no longer changed (committed or discarded)"
	changedWhileLoading = "changed while loading; reopen"
)

// LoadDiff loads one lazy diff. A version whose content history stored is
// diffed from those bytes (frozen: it never changes). Otherwise only the
// latest, still dirty version of a path can be shown live, and only while
// git's output still matches its fingerprint: the working tree or index
// may have moved on since the poll.
func (c *Collector) LoadDiff(ctx context.Context, req model.DiffRequest) model.Diff {
	ctx, cancel := context.WithTimeout(ctx, diffTimeout)
	defer cancel()
	var sv *StoredVersion
	if req.Side != model.SideCommit && req.VersionID != "" {
		v, ok, err := c.journal.Snapshot(ctx, req.VersionID)
		if err == nil && ok {
			sv = &v
			if c.sensitive(v) {
				// Excluded content is never shown as a snapshot, even when
				// an older policy stored it or the HEAD side is reachable.
				sv.Snapshot = SnapExcluded
			} else if d, ok := c.frozen(ctx, req, v); ok {
				return d
			}
		}
	}
	if req.Side == model.SidePrior {
		return model.Diff{Unavailable: c.notStored(sv)}
	}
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
			return model.Diff{Unavailable: "superseded; " + c.notStored(sv), Size: sizeOf(sv)}
		case rec.ended || rec.seq == 0:
			return model.Diff{Unavailable: endedReason + "; " + c.notStored(sv), Size: sizeOf(sv)}
		}
	}
	d := c.liveDiff(ctx, lc, req, rec)
	if req.Side != model.SideCommit && d.Unavailable == "" {
		d.Tag = "live"
		if (sv != nil && sv.Snapshot == SnapExcluded) || c.excluded(req.Path) || (req.OrigPath != "" && c.excluded(req.OrigPath)) {
			d.Tag = "live · not stored"
		}
	}
	return d
}

func sizeOf(sv *StoredVersion) int64 {
	if sv == nil {
		return 0
	}
	return sv.Size
}

// liveDiff runs git in the checkout for a diff of its current state.
func (c *Collector) liveDiff(ctx context.Context, lc liveCheckout, req model.DiffRequest, rec verRec) model.Diff {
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
		return len(out) > 0 && oidMatches(from, rec.fp.IndexOID) && workMatches(dir, req.Path, rec.fp.Work)
	default: // untracked
		return workMatches(dir, req.Path, rec.fp.Work)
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
