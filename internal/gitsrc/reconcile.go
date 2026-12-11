package gitsrc

import (
	"fmt"
	"reflect"
	"time"

	"github.com/psfranchi/repolens/internal/model"
)

// Fingerprint identifies one observed state of a dirty path: its status
// letters, the inputs of both comparisons (HEAD blob or rename source, index
// blob) and the working file's content. A new fingerprint is a new file
// version.
type Fingerprint struct {
	X, Y          byte
	AlsoUntracked bool // an untracked file sits at a path whose deletion is staged
	OrigPath      string
	HeadOID       string
	IndexOID      string
	Work          string // working content identity (see workID), or "absent"
}

// fingerprint is the fingerprint of a snapshot entry whose working content
// identity is work.
func fingerprint(e entry, s Snapshot, work string) Fingerprint {
	return Fingerprint{X: e.X, Y: e.Y, AlsoUntracked: e.alsoUntracked, OrigPath: e.OrigPath,
		HeadOID: s.HeadOID[e.Path], IndexOID: s.IndexOID[e.Path], Work: work}
}

// tracker is the per-checkout memory between polls: the last snapshot, the
// fingerprint and version count of every dirty path. It is owned by one
// worktree loop and needs no locking. A Journal persists it (rec) and
// rehydrates it after a restart (newTracker with a Resume).
type tracker struct {
	ident   model.Worktree // identity, plus the branch the worktree list saw
	started bool
	snap    Snapshot
	fp      map[string]Fingerprint
	seq     map[string]int
	latest  map[string]model.FileVersion
	acts    int
	sent    model.Worktree // last header reported, for change detection
	hasSent bool

	// Restart: the first poll reports what changed while RepoLens was not
	// running, after a gap from lastSeen.
	resuming     bool
	lastSeen     time.Time
	dirtyAtStart []string

	polled  time.Time              // when the last successful poll ran
	curFP   map[string]Fingerprint // fingerprints of the poll being reconciled
	pending []model.Activity       // gaps to report with the next update
	rec     pollRecord             // what the last reconcile observed, to persist
}

// pollRecord is what one poll adds to history.
type pollRecord struct {
	head     bool // HEAD or branch changed (or first poll): record it
	versions []VersionRecord
	obs      []Observation
	commits  []CommitRecord
	paths    []string  // dirty paths with a new fingerprint
	gone     []string  // paths that left the status
	since    time.Time // the previous poll (zero: none): changes happened after it
}

func (r pollRecord) empty() bool {
	return !r.head && len(r.versions)+len(r.obs)+len(r.commits)+len(r.paths)+len(r.gone) == 0
}

// Offline gaps: a heartbeat is recorded every heartbeatEvery; a stretch
// without one longer than offlineAfter is a gap.
const (
	heartbeatEvery = 30 * time.Second
	offlineAfter   = 2 * heartbeatEvery
	suspendAfter   = 2 * time.Minute
)

// Labels of versions and activities first seen after a restart.
const (
	resumedFrom  = "changed while RepoLens was not running"
	startupFrom  = "At startup (dirty)"
	newFrom      = "First seen (new worktree)" // a checkout created while monitored
	notRunning   = "RepoLens was not running"
	wasSuspended = "RepoLens was suspended"
)

func newTracker(ident model.Worktree, r Resume) *tracker {
	t := &tracker{
		ident: model.Worktree{ID: r.ID, Project: ident.Project, Path: ident.Path, Linked: ident.Linked,
			Branch: ident.Branch, Head: ident.Head, Detached: ident.Detached, Unborn: ident.Unborn, New: ident.New || r.New},
		fp:     map[string]Fingerprint{},
		seq:    map[string]int{},
		latest: map[string]model.FileVersion{},
	}
	if t.ident.ID == "" {
		t.ident.ID = ident.ID
	}
	if r.First {
		return t
	}
	t.started, t.resuming = true, true
	t.acts, t.lastSeen, t.dirtyAtStart = r.Acts, r.LastSeen, r.DirtyAtStart
	t.snap = Snapshot{OID: r.Head.OID, Branch: r.Head.Branch, Detached: r.Head.Detached, Unborn: r.Head.Unborn,
		IndexOID: map[string]string{}, HeadOID: map[string]string{}}
	for _, p := range r.Paths {
		t.snap.Files = append(t.snap.Files, p.FileStatus)
		if p.AlsoUntracked {
			t.snap.Files = append(t.snap.Files, model.FileStatus{Path: p.Path, X: '?', Y: '?', Untracked: true})
		}
		t.fp[p.Path] = p.fingerprint()
	}
	for k, v := range r.Seq {
		t.seq[k] = v
	}
	for k, v := range r.Latest {
		t.latest[k] = v
	}
	return t
}

// fingerprint is the recorded fingerprint of the path. An identity that
// was not persisted is replaced by the file's metadata: unchanged metadata
// keeps the version (see workIDs).
func (p PathState) fingerprint() Fingerprint {
	work := p.Work
	if work == "" {
		work = statID(p.Stat)
	}
	return Fingerprint{X: p.X, Y: p.Y, AlsoUntracked: p.AlsoUntracked, OrigPath: p.OrigPath,
		HeadOID: p.HeadOID, IndexOID: p.IndexOID, Work: work}
}

// reconcile folds one successful poll into the tracker and returns the
// resulting update. It does no IO: fp holds the fingerprint of every path in
// cur (see fingerprint), head is set when HEAD moved to a commit.
func reconcile(t *tracker, cur Snapshot, fp map[string]Fingerprint, head *HeadInfo, now time.Time) (u model.Update) {
	u = model.Update{Worktree: t.header(cur, now)}
	t.rec, t.curFP = pollRecord{since: t.polled}, fp
	t.polled = now
	defer t.flushPending(&u) // u is the named result: queued gaps go out with it
	if !t.started {
		t.started = true
		t.rec.head = true
		t.startup(&u, cur, now)
		t.snap, t.fp = cur, fp
		return u
	}
	resuming := t.resuming
	if resuming {
		t.resuming = false
		u.Worktree.DirtyAtStart = t.dirtyAtStart
		if !t.lastSeen.IsZero() && now.Sub(t.lastSeen) > offlineAfter {
			t.gap(notRunning, t.lastSeen, now)
		}
	}
	prev := t.snap
	headMoved := cur.OID != prev.OID || cur.Unborn != prev.Unborn
	var commit *model.Commit
	if headMoved || branchChanged(prev, cur) {
		t.rec.head = true
		commit = t.headEvent(&u, prev, cur, head, now)
	}

	inCur := map[string]bool{}
	var saved, staged []model.FileVersion
	from := ""
	if resuming {
		from = resumedFrom
	}
	for _, e := range cur.entries() {
		inCur[e.Path] = true
		old, had := t.fp[e.Path]
		nfp := fp[e.Path]
		if had && old == nfp {
			continue
		}
		t.rec.paths = append(t.rec.paths, e.Path)
		v := t.version(e, cur, now, from)
		switch {
		case had && old.Work == nfp.Work && headMoved && headExplains(head, e.Path, old, nfp):
			// Explained by the HEAD move (e.g. the staged half was committed).
			u.Events = append(u.Events, model.Event{Version: &v})
		case had && old.Work == nfp.Work && !resuming:
			staged = append(staged, v) // working file untouched: index change
		default:
			saved = append(saved, v)
		}
	}
	if resuming {
		summary := ""
		if len(saved) > 0 {
			summary = fmt.Sprintf("%d %s %s", len(saved), pluralFile(len(saved)), resumedFrom)
		}
		t.activity(&u, model.ActivitySave, KindResume, saved, summary, now)
	} else {
		t.activity(&u, model.ActivitySave, KindSave, saved, "", now)
		t.activity(&u, model.ActivityStage, KindStage, staged, "", now)
	}

	for _, f := range prev.Files {
		if inCur[f.Path] {
			continue
		}
		if contains(t.rec.gone, f.Path) {
			continue // a staged deletion kept as untracked lists the path twice
		}
		t.rec.gone = append(t.rec.gone, f.Path)
		v, ok := t.latest[f.Path]
		if !ok {
			continue
		}
		v.State = model.Resolved
		if commit != nil {
			if sha, ok := head.committedIn(f.Path); ok {
				v.State, v.CommitSHA = model.Committed, short(sha)
			}
		}
		delete(t.latest, f.Path)
		t.rec.versions = append(t.rec.versions, VersionRecord{Version: v})
		u.Events = append(u.Events, model.Event{Version: &v})
	}
	t.snap, t.fp = cur, fp
	return u
}

// headExplains reports whether a HEAD move accounts for a path's changed
// fingerprint: its HEAD blob changed, or a listed commit touched it. An
// index change next to an unrelated commit is the user's own (staged).
func headExplains(head *HeadInfo, path string, old, cur Fingerprint) bool {
	if old.HeadOID != cur.HeadOID {
		return true
	}
	if head == nil {
		return false
	}
	_, ok := head.committedIn(path)
	return ok
}

// gap queues a gap activity for the next update.
func (t *tracker) gap(what string, from, to time.Time) {
	t.pending = append(t.pending, model.Activity{ID: t.nextID(), Worktree: t.ident.ID, Type: model.ActivityGap,
		Source: model.SourceUnknown, Start: from, End: to, Summary: what + " " + span(from, to)})
}

// flushPending adds queued gaps to the update and the record.
func (t *tracker) flushPending(u *model.Update) {
	for _, a := range t.pending {
		u.Events = append(u.Events, model.Event{Activity: a})
		t.rec.obs = append(t.rec.obs, Observation{Activity: a, Kind: KindGap})
	}
	t.pending = nil
}

// span formats a time range: "14:02–15:40", with dates when it spans days.
func span(from, to time.Time) string {
	from, to = from.Local(), to.Local()
	if from.YearDay() == to.YearDay() && from.Year() == to.Year() {
		return from.Format("15:04") + "–" + to.Format("15:04")
	}
	return from.Format("Jan 02 15:04") + " – " + to.Format("Jan 02 15:04")
}

// startup reports every path dirty at the first poll as version 1 (a new
// checkout's baseline, labelled as such), grouped in
// one activity. A clean checkout produces no events.
func (t *tracker) startup(u *model.Update, cur Snapshot, now time.Time) {
	from, what := startupFrom, "dirty at startup"
	if t.ident.New {
		from, what = newFrom, "when the worktree was first seen"
	}
	var vs []model.FileVersion
	for _, e := range cur.entries() {
		t.rec.paths = append(t.rec.paths, e.Path)
		vs = append(vs, t.version(e, cur, now, from))
		u.Worktree.DirtyAtStart = append(u.Worktree.DirtyAtStart, e.Path)
	}
	summary := fmt.Sprintf("%d %s %s", len(vs), pluralFile(len(vs)), what)
	t.activity(u, model.ActivitySave, KindStartup, vs, summary, now)
}

// headEvent records why HEAD moved or changed branch: new commits (one
// activity each, oldest first; the newest is returned), an amend, a
// rewrite, a reset, a branch switch or a detach.
func (t *tracker) headEvent(u *model.Update, prev, cur Snapshot, head *HeadInfo, now time.Time) *model.Commit {
	switched := branchChanged(prev, cur)
	a := model.Activity{Worktree: t.ident.ID, Type: model.ActivityHead, Source: model.SourceUnknown, Start: now, End: now,
		HeadKind: model.HeadSwitch}
	switch {
	case cur.Unborn:
		a.Summary = fmt.Sprintf("switched to %s (no commits)", cur.Branch)
	case switched && cur.Detached:
		a.Summary = "detached HEAD at " + short(cur.OID)
	case switched:
		a.Summary = fmt.Sprintf("switched to %s at %s", cur.Branch, short(cur.OID))
	case head == nil:
		a.Summary, a.HeadKind = "HEAD moved to "+short(cur.OID), model.HeadRewrite
	case head.Kind == model.HeadReset:
		a.Summary = fmt.Sprintf("reset back %d %s to %s", head.Replaced, pluralWord(head.Replaced, "commit"), short(cur.OID))
		a.HeadKind = model.HeadReset
	case head.Kind == model.HeadRewrite:
		a.HeadKind = model.HeadRewrite
		a.Summary = fmt.Sprintf("HEAD moved to %s (history rewritten)", short(cur.OID))
		if head.Replaced > 0 {
			a.Summary = fmt.Sprintf("%s rewritten: %d %s replaced (reset/rebase/amend)", branchName(cur),
				head.Replaced, pluralWord(head.Replaced, "commit"))
		}
	default:
		return t.commits(u, head, now)
	}
	a.ID = t.nextID()
	u.Events = append(u.Events, model.Event{Activity: a})
	t.rec.obs = append(t.rec.obs, Observation{Activity: a, Kind: KindHead})
	if head != nil && head.Kind == model.HeadRewrite && len(head.Commits) > 0 {
		return t.commits(u, head, now)
	}
	return nil
}

func branchName(s Snapshot) string {
	if s.Detached {
		return "HEAD"
	}
	return s.Branch
}

// commits adds one commit activity per new commit, oldest first (ending a
// nanosecond apart so the newest sorts on top), and returns the newest.
func (t *tracker) commits(u *model.Update, head *HeadInfo, now time.Time) *model.Commit {
	var last *model.Commit
	n := len(head.Commits)
	for i, ci := range head.Commits {
		c := t.commit(ci)
		end := now.Add(-time.Duration(n-1-i) * time.Nanosecond)
		a := model.Activity{ID: t.nextID(), Worktree: t.ident.ID, Type: model.ActivityCommit, Source: model.SourceUnknown,
			Start: end, End: end, CommitSHA: c.SHA, Summary: ci.Subject, HeadKind: head.Kind}
		for _, f := range c.Files {
			a.Files = append(a.Files, f.Path)
		}
		switch {
		case head.Kind == model.HeadAmend:
			a.Summary = fmt.Sprintf("%s (amends %s)", ci.Subject, short(head.Prev))
		case i == 0 && head.More > 0:
			a.Summary += fmt.Sprintf(" (+%d earlier %s not listed)", head.More, pluralWord(head.More, "commit"))
		}
		u.Events = append(u.Events, model.Event{Commit: &c, Activity: a})
		t.rec.obs = append(t.rec.obs, Observation{Activity: a, Kind: KindCommit})
		t.rec.commits = append(t.rec.commits, commitRecord(ci, a.ID, head.Kind == model.HeadRewrite))
		last = &c
	}
	return last
}

// backfill lists commits made before monitoring started: one commit
// activity each at its author time, already seen.
func (t *tracker) backfill(u *model.Update, cs []CommitInfo) {
	for _, ci := range cs {
		c := t.commit(ci)
		c.Backfilled = true
		a := model.Activity{ID: t.nextID(), Worktree: t.ident.ID, Type: model.ActivityCommit, Source: model.SourceUnknown,
			Start: ci.AuthorTime, End: ci.AuthorTime, CommitSHA: c.SHA, Summary: ci.Subject}
		for _, f := range c.Files {
			a.Files = append(a.Files, f.Path)
		}
		u.Events = append(u.Events, model.Event{Commit: &c, Activity: a})
		t.rec.obs = append(t.rec.obs, Observation{Activity: a, Kind: KindCommit})
		rec := commitRecord(ci, a.ID, false)
		rec.Backfilled, rec.Seen = true, true
		t.rec.commits = append(t.rec.commits, rec)
	}
}

func commitRecord(ci CommitInfo, activity string, rewritten bool) CommitRecord {
	return CommitRecord{OID: ci.OID, Subject: ci.Subject, Author: ci.Author, Time: ci.AuthorTime, Parents: ci.Parents,
		Files: ci.Files, Activity: activity, Rewritten: rewritten}
}

func branchChanged(prev, cur Snapshot) bool {
	return cur.Branch != prev.Branch || cur.Detached != prev.Detached
}

func (t *tracker) commit(h CommitInfo) model.Commit {
	c := model.Commit{SHA: short(h.OID), Worktree: t.ident.ID, Subject: h.Subject, Author: h.Author, Time: h.AuthorTime}
	for _, p := range h.Parents {
		c.Parents = append(c.Parents, short(p))
	}
	for _, f := range h.Files {
		c.Files = append(c.Files, model.FilePatch{Path: f, Diff: model.Diff{Lazy: true}})
	}
	return c
}

// version records a new version of a dirty path, with lazy diffs for the
// sides it has and labels naming what they compare.
func (t *tracker) version(f entry, cur Snapshot, now time.Time, from string) model.FileVersion {
	t.seq[f.Path]++
	seq := t.seq[f.Path]
	v := model.FileVersion{ID: model.VersionID(t.ident.ID, f.Path, seq), Worktree: t.ident.ID, Path: f.Path, Seq: seq,
		ObservedAt: now, OrigPath: f.OrigPath}
	head := "HEAD " + short(cur.OID)
	if cur.Unborn {
		head = "HEAD (no commits)"
	}
	lazy := model.Diff{Lazy: true}
	switch {
	case f.Untracked:
		v.State, v.From, v.To, v.Diff = model.Untracked, "untracked", "working tree", lazy
	case f.alsoUntracked:
		v.State, v.From, v.To, v.StagedDiff, v.Diff = model.Staged, head, "index, untracked file kept", lazy, lazy
		v.WorkingUntracked = true
	case f.Conflict || f.X == '.':
		v.State, v.From, v.To, v.Diff = model.Uncommitted, "Index", "working tree", lazy
	case f.Y == '.':
		v.State, v.From, v.To, v.StagedDiff = model.Staged, head, "index", lazy
	default:
		v.State, v.From, v.To, v.Diff, v.StagedDiff = model.PartiallyStaged, head, "working tree", lazy, lazy
	}
	if from != "" {
		v.From = from
	}
	t.latest[f.Path] = v
	fp := t.curFP[f.Path]
	t.rec.versions = append(t.rec.versions, VersionRecord{Version: v, New: true, AtStartup: from == startupFrom || from == newFrom,
		Resumed: from == resumedFrom, X: f.X, Y: f.Y, Untracked: f.Untracked || f.alsoUntracked,
		HeadOID: fp.HeadOID, IndexOID: fp.IndexOID})
	return v
}

// activity appends one activity covering the versions, each carried by its
// own event (only the last carries the activity).
func (t *tracker) activity(u *model.Update, typ model.ActivityType, kind string, vs []model.FileVersion, summary string, now time.Time) {
	if len(vs) == 0 {
		return
	}
	a := model.Activity{ID: t.nextID(), Worktree: t.ident.ID, Type: typ, Source: model.SourceUnknown,
		Start: now, End: now, Saves: []time.Time{now}, Summary: summary}
	for _, v := range vs {
		a.Files = append(a.Files, v.Path)
		a.VersionIDs = append(a.VersionIDs, v.ID)
	}
	for i := range vs {
		e := model.Event{Version: &vs[i]}
		if i == len(vs)-1 {
			e.Activity = a
		}
		u.Events = append(u.Events, e)
	}
	t.rec.obs = append(t.rec.obs, Observation{Activity: a, Kind: kind})
}

func (t *tracker) nextID() string {
	t.acts++
	return fmt.Sprintf("%s#%d", t.ident.ID, t.acts)
}

// header is the worktree as this poll sees it.
func (t *tracker) header(cur Snapshot, now time.Time) model.Worktree {
	w := t.ident
	w.Branch, w.Detached, w.Unborn = cur.Branch, cur.Detached, cur.Unborn
	if cur.Detached {
		w.Branch = "(detached)"
	}
	w.Head = short(cur.OID)
	w.Status = cur.Files
	w.RefreshedAt = now
	return w
}

// fail reports a failed poll: the last good status stays, marked stale.
func (t *tracker) fail(msg string, now time.Time) model.Update {
	w := t.ident
	if t.hasSent {
		w = t.sent
	}
	w.DirtyAtStart = nil
	w.Err, w.Stale, w.RefreshedAt = msg, true, now
	u := model.Update{Worktree: w}
	t.rec = pollRecord{}
	t.flushPending(&u)
	return u
}

// worthSending reports whether an update carries events or a header change
// (timings aside), remembering the header it lets through.
func (t *tracker) worthSending(u model.Update) bool {
	h := u.Worktree
	h.DirtyAtStart, h.RefreshedAt, h.RefreshTook = nil, time.Time{}, 0
	if t.hasSent && len(u.Events) == 0 && reflect.DeepEqual(h, t.sent) {
		return false
	}
	t.sent, t.hasSent = h, true
	return true
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func pluralFile(n int) string { return pluralWord(n, "file") }

func pluralWord(n int, w string) string {
	if n == 1 {
		return w
	}
	return w + "s"
}
