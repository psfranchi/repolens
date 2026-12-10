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

// HeadInfo describes a new HEAD commit, fetched when HEAD moved.
type HeadInfo struct {
	OID     string
	Author  string
	Time    time.Time
	Parents []string // full SHAs
	Subject string
	Files   []string // paths the commit changed (first parent, or all for a root)
	// Ahead is how many commits lead from the previous HEAD to this one when
	// the previous HEAD is an ancestor (all commits when it was unborn), 0
	// otherwise (reset, rebase, unrelated branch).
	Ahead int
	// Changed maps each path changed by those commits to the full SHA of the
	// newest one that changed it; nil when only this commit is new.
	Changed map[string]string
}

// committedIn returns the full SHA of the commit that committed path, if
// any of the new commits changed it.
func (h *HeadInfo) committedIn(path string) (string, bool) {
	if h.Changed != nil {
		sha, ok := h.Changed[path]
		return sha, ok
	}
	return h.OID, contains(h.Files, path)
}

// tracker is the per-checkout memory between polls: the last snapshot, the
// fingerprint and version count of every dirty path. It is owned by one
// worktree loop and needs no locking. It stays in gitsrc until M3 persists
// versions.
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
}

func newTracker(ident model.Worktree) *tracker {
	return &tracker{
		ident: model.Worktree{ID: ident.ID, Project: ident.Project, Path: ident.Path, Linked: ident.Linked,
			Branch: ident.Branch, Head: ident.Head, Detached: ident.Detached, Unborn: ident.Unborn},
		fp:     map[string]Fingerprint{},
		seq:    map[string]int{},
		latest: map[string]model.FileVersion{},
	}
}

// reconcile folds one successful poll into the tracker and returns the
// resulting update. It does no IO: fp holds the fingerprint of every path in
// cur (see fingerprint), head is set when HEAD moved to a commit.
func reconcile(t *tracker, cur Snapshot, fp map[string]Fingerprint, head *HeadInfo, now time.Time) model.Update {
	u := model.Update{Worktree: t.header(cur, now)}
	if !t.started {
		t.started = true
		t.startup(&u, cur, now)
		t.snap, t.fp = cur, fp
		return u
	}
	prev := t.snap
	headMoved := cur.OID != prev.OID || cur.Unborn != prev.Unborn
	var commit *model.Commit
	if headMoved || branchChanged(prev, cur) {
		commit = t.headEvent(&u, prev, cur, head, now)
	}

	inCur := map[string]bool{}
	var saved, staged []model.FileVersion
	for _, e := range cur.entries() {
		inCur[e.Path] = true
		old, had := t.fp[e.Path]
		nfp := fp[e.Path]
		if had && old == nfp {
			continue
		}
		v := t.version(e, cur, now, "")
		switch {
		case had && old.Work == nfp.Work && headMoved:
			// Explained by the HEAD move (e.g. the staged half was committed).
			u.Events = append(u.Events, model.Event{Version: &v})
		case had && old.Work == nfp.Work:
			staged = append(staged, v) // working file untouched: index change
		default:
			saved = append(saved, v)
		}
	}
	t.activity(&u, model.ActivitySave, saved, "", now)
	t.activity(&u, model.ActivityStage, staged, "", now)

	for _, f := range prev.Files {
		if inCur[f.Path] {
			continue
		}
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
		t.latest[f.Path] = v
		u.Events = append(u.Events, model.Event{Version: &v})
	}
	t.snap, t.fp = cur, fp
	return u
}

// startup reports every path dirty at the first poll as version 1, grouped in
// one activity. A clean checkout produces no events.
func (t *tracker) startup(u *model.Update, cur Snapshot, now time.Time) {
	var vs []model.FileVersion
	for _, e := range cur.entries() {
		vs = append(vs, t.version(e, cur, now, "At startup (dirty)"))
		u.Worktree.DirtyAtStart = append(u.Worktree.DirtyAtStart, e.Path)
	}
	summary := fmt.Sprintf("%d %s dirty at startup", len(vs), pluralFile(len(vs)))
	t.activity(u, model.ActivitySave, vs, summary, now)
}

// headEvent records why HEAD moved or changed branch: a new commit
// (returned), a branch switch, a detach or a reset/rebase.
func (t *tracker) headEvent(u *model.Update, prev, cur Snapshot, head *HeadInfo, now time.Time) *model.Commit {
	switched := branchChanged(prev, cur)
	a := model.Activity{Worktree: t.ident.ID, Type: model.ActivityHead, Source: model.SourceUnknown, Start: now, End: now}
	switch {
	case cur.Unborn:
		a.Summary = fmt.Sprintf("switched to %s (no commits)", cur.Branch)
	case !switched && head != nil && (prev.Unborn || head.Ahead >= 1):
		c := t.commit(head)
		a.Type, a.CommitSHA, a.Summary = model.ActivityCommit, c.SHA, head.Subject
		for _, f := range c.Files {
			a.Files = append(a.Files, f.Path)
		}
		if head.Ahead > 1 {
			a.Summary += fmt.Sprintf(" (+%d earlier %s; M3 lists them)", head.Ahead-1, pluralWord(head.Ahead-1, "commit"))
		}
		a.ID = t.nextID()
		u.Events = append(u.Events, model.Event{Commit: &c, Activity: a})
		return &c
	case cur.Detached:
		a.Summary = "detached HEAD at " + short(cur.OID)
	case switched:
		a.Summary = fmt.Sprintf("switched to %s at %s", cur.Branch, short(cur.OID))
	default:
		a.Summary = fmt.Sprintf("HEAD moved to %s (reset/rebase?)", short(cur.OID))
	}
	a.ID = t.nextID()
	u.Events = append(u.Events, model.Event{Activity: a})
	return nil
}

func branchChanged(prev, cur Snapshot) bool {
	return cur.Branch != prev.Branch || cur.Detached != prev.Detached
}

func (t *tracker) commit(h *HeadInfo) model.Commit {
	c := model.Commit{SHA: short(h.OID), Worktree: t.ident.ID, Subject: h.Subject, Author: h.Author, Time: h.Time}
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
	return v
}

// activity appends one activity covering the versions, each carried by its
// own event (only the last carries the activity).
func (t *tracker) activity(u *model.Update, typ model.ActivityType, vs []model.FileVersion, summary string, now time.Time) {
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
	return model.Update{Worktree: w}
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
