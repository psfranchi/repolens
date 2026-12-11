// Package model holds RepoLens domain types. It is pure: no IO, no Git, no
// storage. The UI consumes a State fed either by fixture scenarios or, in
// later milestones, by live collectors.
package model

import (
	"fmt"
	"slices"
	"sort"
	"time"
)

// Source says who produced an activity, when known.
type Source string

// Known activity sources.
const (
	SourceManual  Source = "manual"
	SourceCodex   Source = "codex"
	SourceClaude  Source = "claude"
	SourceUnknown Source = "unknown"
)

// ActivityType classifies a timeline entry.
type ActivityType string

// Activity types shown on the timeline.
const (
	ActivitySave   ActivityType = "save"
	ActivityStage  ActivityType = "stage"
	ActivityCommit ActivityType = "commit"
	ActivityAgent  ActivityType = "agent"
	ActivityHead   ActivityType = "head" // branch switch, reset or rebase
	ActivityGap    ActivityType = "gap"  // RepoLens was not running or suspended
)

// Head kinds say how HEAD moved, for commit and head activities.
const (
	HeadSwitch  = "switch"  // another branch, a detached HEAD or an unborn branch
	HeadAmend   = "amend"   // the tip commit was replaced
	HeadRewrite = "rewrite" // commits replaced: rebase, reset and recommit
	HeadReset   = "reset"   // moved back to an ancestor
)

// Project is a monitored repository with one or more worktrees.
type Project struct {
	Name      string
	Worktrees []Worktree
}

// Worktree is one checkout of a project.
type Worktree struct {
	ID           string // stable key, e.g. "api:feat/rate-limit"
	Project      string
	Branch       string
	Path         string
	Linked       bool     // linked (non-main) git worktree
	Head         string   // short SHA of HEAD
	DirtyAtStart []string // paths already dirty when monitoring started
	// New: first seen while its repository was already monitored (a
	// worktree created since, by an agent or by hand). Its DirtyAtStart is
	// the baseline it was created with, not work left from before.
	New           bool
	UnseenCommits []string // short SHAs the user has not opened yet

	// Live checkouts only; fixtures leave these zero.
	Detached bool         // HEAD is not on a branch
	Unborn   bool         // no commits yet
	Status   []FileStatus // git status of the checkout, path order
	Err      string       // last refresh error, empty when it succeeded
	Stale    bool         // Status is from an earlier, successful refresh
	// HelpersDisabled: the checkout's own config names programs git would
	// run (filters, diff drivers, fsmonitor); they were neutralised.
	HelpersDisabled bool
	// WatchMode: why the checkout is polled although filesystem events
	// are on (e.g. "polling: inotify limit"); empty otherwise.
	WatchMode string
	// Watched: refreshed on filesystem events, not on the poll interval.
	Watched     bool
	RefreshedAt time.Time
	RefreshTook time.Duration
}

// Activity is one timeline entry. A burst of rapid saves is a single
// Activity whose Saves holds the individual save times.
type Activity struct {
	ID         string
	Worktree   string
	Type       ActivityType
	Source     Source
	Start, End time.Time
	Files      []string
	Saves      []time.Time // individual events grouped into this entry
	VersionIDs []string    // file versions this activity produced
	CommitSHA  string      // set for commit activities
	Summary    string
	HeadKind   string // live: how HEAD moved (HeadSwitch, ...), empty for plain commits
	// Attribution says how sure the source is (live agent monitoring);
	// empty for fixtures and plain git activity.
	Attribution Attribution
	// Turns are the agent interactions (Interaction IDs) the activity
	// happened during or, for an agent activity, the one it shows.
	Turns []string
}

// Attribution says how sure RepoLens is that an agent made a change.
type Attribution string

// Attribution levels, weakest first.
const (
	AttributionObserved   Attribution = "observed"             // seen in git only
	AttributionDuringTurn Attribution = "observed_during_turn" // while an agent turn was open
	AttributionReported   Attribution = "reported"             // the agent reported the change
)

// Reattribution upgrades a recorded activity's source in place once agent
// events explain it.
type Reattribution struct {
	Activity    string // activity ID
	Source      Source
	Attribution Attribution
	Turns       []string // interactions to link, added to the activity's
}

// Hunk is one block of a unified diff.
type Hunk struct {
	Header string
	Lines  []DiffLine
}

// DiffLine is one line of a hunk. Kind is ' ', '+' or '-'.
type DiffLine struct {
	Kind byte
	Text string
}

// Changed reports whether the line is an addition or deletion.
func (l DiffLine) Changed() bool { return l.Kind == '+' || l.Kind == '-' }

// Diff is a file's change: hunks, or a reason why no preview is available.
type Diff struct {
	Hunks       []Hunk
	Unavailable string // non-empty for binary or oversized files
	Size        int64  // file size in bytes, reported with Unavailable
	Lazy        bool   // not loaded yet: ask the source for it (zero = loaded)
	Tag         string // live: where the diff came from, e.g. "frozen 14:20" or "live"
}

// CommitState says whether a file version has been committed.
type CommitState int

// Commit states of a file version.
const (
	Uncommitted CommitState = iota
	Staged
	PartiallyStaged
	Committed
	Untracked // new file not yet added to the index
	Resolved  // left git status without a commit (reverted, discarded)
)

// FileVersion is one observed state of a file in a worktree.
type FileVersion struct {
	ID         string
	Worktree   string
	Path       string
	Seq        int // 1-based per (worktree, path)
	ObservedAt time.Time
	From, To   string // comparison labels for the first version of a path
	State      CommitState
	CommitSHA  string
	Diff       Diff // fixtures: the change; live: index → working tree
	StagedDiff Diff // live only: HEAD → index
	// Live only: OrigPath is the rename source of the staged side;
	// WorkingUntracked means Diff shows an untracked file at the path
	// (nothing → working tree) next to its staged deletion.
	OrigPath         string
	WorkingUntracked bool
	// Snapshot says what history stored of the version's content: "stored",
	// "excluded", "binary", "too_large", "evicted", "absent" or "" (none).
	Snapshot string
}

// Label is the short version name, e.g. "v2".
func (v FileVersion) Label() string { return fmt.Sprintf("v%d", v.Seq) }

// FilePatch is one file's change inside a commit.
type FilePatch struct {
	Path string
	Diff Diff
}

// Commit is a Git commit with its per-file patch.
type Commit struct {
	SHA      string
	Worktree string
	Subject  string
	Author   string
	Time     time.Time
	Parents  []string
	Files    []FilePatch
	// Backfilled: listed when monitoring started, not observed landing.
	Backfilled bool
}

// IsMerge reports whether the commit has more than one parent.
func (c Commit) IsMerge() bool { return len(c.Parents) > 1 }

// Event is one scripted change applied to a State, At an offset from start.
type Event struct {
	At       time.Duration
	Activity Activity
	Version  *FileVersion
	Commit   *Commit // when set, becomes the worktree HEAD and is unseen
	// Restored: loaded from history at startup. It changes neither HEAD nor
	// unseen commits (the restored worktree header carries those).
	Restored bool
	// Reattribute changes an existing activity's source in place.
	Reattribute *Reattribution
	// Interaction adds or replaces an agent turn.
	Interaction *Interaction
}

type reviewKey struct{ worktree, path string }

// State is everything the UI renders.
type State struct {
	Projects   []Project
	Activities []Activity
	Versions   map[string]FileVersion
	Commits    map[string]Commit
	// Interactions are agent turns by ID (live agent monitoring).
	Interactions map[string]Interaction
	reviewed     map[reviewKey]string // review pointer: (worktree, path) → version ID
	// waiting holds re-attributions that arrived before their activity
	// (the attributor can be faster than the collector), oldest first.
	waiting []Reattribution
}

// maxWaiting bounds re-attributions waiting for an activity that never
// arrives.
const maxWaiting = 256

// NewState returns an empty State ready for use.
func NewState() *State {
	return &State{
		Versions: map[string]FileVersion{},
		Commits:  map[string]Commit{},
		reviewed: map[reviewKey]string{},

		Interactions: map[string]Interaction{},
	}
}

// Worktree returns the worktree with the given ID.
func (s *State) Worktree(id string) (*Worktree, bool) {
	for pi := range s.Projects {
		for wi := range s.Projects[pi].Worktrees {
			if s.Projects[pi].Worktrees[wi].ID == id {
				return &s.Projects[pi].Worktrees[wi], true
			}
		}
	}
	return nil, false
}

// WorktreeIDs returns worktree IDs in stable project order.
func (s *State) WorktreeIDs() []string {
	var ids []string
	for _, p := range s.Projects {
		for _, w := range p.Worktrees {
			ids = append(ids, w.ID)
		}
	}
	return ids
}

// Timeline returns a worktree's activities, newest first. Activities
// ending at the same time list the one added last first (a poll adds
// commits oldest first), except gaps, which go below: they end when
// monitoring resumed, before what it then observed.
func (s *State) Timeline(worktree string) []Activity {
	var out []Activity
	for i := len(s.Activities) - 1; i >= 0; i-- {
		if a := s.Activities[i]; a.Worktree == worktree {
			out = append(out, a)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].End.Equal(out[j].End) {
			return out[i].End.After(out[j].End)
		}
		// A gap ending when monitoring resumed sits below what resumed.
		return out[i].Type != ActivityGap && out[j].Type == ActivityGap
	})
	return out
}

// Activity returns the activity with the given ID.
func (s *State) Activity(id string) (Activity, bool) {
	for _, a := range s.Activities {
		if a.ID == id {
			return a, true
		}
	}
	return Activity{}, false
}

// LastActivity returns the newest activity of a worktree.
func (s *State) LastActivity(worktree string) (Activity, bool) {
	tl := s.Timeline(worktree)
	if len(tl) == 0 {
		return Activity{}, false
	}
	return tl[0], true
}

// LatestVersion returns the newest version of a path in a worktree.
func (s *State) LatestVersion(worktree, path string) (FileVersion, bool) {
	var best FileVersion
	found := false
	for _, v := range s.Versions {
		if v.Worktree == worktree && v.Path == path && (!found || v.Seq > best.Seq) {
			best, found = v, true
		}
	}
	return best, found
}

// PriorVersion returns the version observed just before v, if any.
func (s *State) PriorVersion(v FileVersion) (FileVersion, bool) {
	for _, o := range s.Versions {
		if o.Worktree == v.Worktree && o.Path == v.Path && o.Seq == v.Seq-1 {
			return o, true
		}
	}
	return FileVersion{}, false
}

// ToReview returns the latest version of every path whose latest version has
// not been reviewed and is still pending (not committed or resolved), ordered
// by path.
func (s *State) ToReview(worktree string) []FileVersion {
	latest := map[string]FileVersion{}
	for _, v := range s.Versions {
		if v.Worktree != worktree {
			continue
		}
		if cur, ok := latest[v.Path]; !ok || v.Seq > cur.Seq {
			latest[v.Path] = v
		}
	}
	var out []FileVersion
	for _, v := range latest {
		if v.State == Committed || v.State == Resolved {
			continue
		}
		if s.reviewed[reviewKey{worktree, v.Path}] != v.ID {
			out = append(out, v)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

// UnreadCount is the number of files in a worktree awaiting review.
func (s *State) UnreadCount(worktree string) int { return len(s.ToReview(worktree)) }

// MarkReviewed moves the review pointer of the version's path forward to
// exactly that version. Newer versions of the same path stay unread; marking
// an older version never moves the pointer back.
func (s *State) MarkReviewed(versionID string) bool {
	v, ok := s.Versions[versionID]
	if !ok {
		return false
	}
	k := reviewKey{v.Worktree, v.Path}
	if cur, ok := s.reviewed[k]; ok && s.Versions[cur].Seq > v.Seq {
		return true
	}
	s.reviewed[k] = v.ID
	return true
}

// RestoreReview sets a path's review pointer as history recorded it.
func (s *State) RestoreReview(worktree, path, versionID string) {
	s.reviewed[reviewKey{worktree, path}] = versionID
}

// ReviewedVersion returns the version ID the review pointer of a path is on.
func (s *State) ReviewedVersion(worktree, path string) (string, bool) {
	id, ok := s.reviewed[reviewKey{worktree, path}]
	return id, ok
}

// IsReviewed reports whether v is the reviewed version of its path or older
// than it.
func (s *State) IsReviewed(v FileVersion) bool {
	id, ok := s.reviewed[reviewKey{v.Worktree, v.Path}]
	if !ok {
		return false
	}
	return id == v.ID || s.Versions[id].Seq > v.Seq
}

// Comparison returns the "from" and "to" labels naming both sides of the
// version's diff, e.g. "Reviewed v1" and "observed 14:20:45".
func (s *State) Comparison(v FileVersion) (from, to string) {
	to = v.To
	if to == "" {
		to = "observed " + v.ObservedAt.Format("15:04:05")
	}
	prior, ok := s.PriorVersion(v)
	if !ok {
		return v.From, to
	}
	if id, _ := s.ReviewedVersion(v.Worktree, v.Path); id == prior.ID {
		return "Reviewed " + prior.Label(), to
	}
	return fmt.Sprintf("%s (observed %s)", prior.Label(), prior.ObservedAt.Format("15:04:05")), to
}

// MarkCommitSeen removes sha from its worktree's unseen commits.
func (s *State) MarkCommitSeen(sha string) {
	c, ok := s.Commits[sha]
	if !ok {
		return
	}
	w, ok := s.Worktree(c.Worktree)
	if !ok {
		return
	}
	kept := w.UnseenCommits[:0]
	for _, u := range w.UnseenCommits {
		if u != sha {
			kept = append(kept, u)
		}
	}
	w.UnseenCommits = kept
}

// Apply adds an event's activity, version, commit and interaction to the
// state. An event without an activity ID only updates its version, commit or
// interaction. An agent activity whose ID is known replaces it in place (a
// running turn grows). A loaded diff is never replaced by a lazy placeholder
// of the same version.
func (s *State) Apply(e Event) {
	if e.Interaction != nil {
		if s.Interactions == nil {
			s.Interactions = map[string]Interaction{}
		}
		s.Interactions[e.Interaction.ID] = *e.Interaction
	}
	if e.Version != nil {
		v := *e.Version
		if old, ok := s.Versions[v.ID]; ok {
			v.Diff = keepLoaded(old.Diff, v.Diff)
			v.StagedDiff = keepLoaded(old.StagedDiff, v.StagedDiff)
		}
		s.Versions[v.ID] = v
	}
	if e.Commit != nil {
		c := *e.Commit
		if old, ok := s.Commits[c.SHA]; ok && c.Backfilled && !old.Backfilled {
			// Another worktree sharing the history lists it at its
			// enrollment: it was seen landing, it is not [pre].
			c = old
		}
		s.Commits[c.SHA] = c
		if w, ok := s.Worktree(e.Commit.Worktree); ok && !e.Restored && !e.Commit.Backfilled {
			w.Head = e.Commit.SHA
			w.UnseenCommits = append(w.UnseenCommits, e.Commit.SHA)
		}
	}
	if e.Activity.ID != "" && !s.replaceAgent(e.Activity) {
		s.Activities = append(s.Activities, e.Activity)
		s.applyWaiting(e.Activity.ID)
	}
	if r := e.Reattribute; r != nil {
		s.reattribute(*r)
	}
}

// reattribute applies a Reattribution to the activity it names, or keeps
// it until that activity arrives.
func (s *State) reattribute(r Reattribution) {
	for i := range s.Activities {
		if a := &s.Activities[i]; a.ID == r.Activity {
			a.Source, a.Attribution = r.Source, r.Attribution
			a.Turns = mergeTurns(a.Turns, r.Turns)
			return
		}
	}
	if len(s.waiting) >= maxWaiting {
		s.waiting = s.waiting[1:]
	}
	s.waiting = append(s.waiting, r)
}

// applyWaiting applies, in arrival order, the re-attributions waiting for
// activity id.
func (s *State) applyWaiting(id string) {
	var mine []Reattribution
	s.waiting = slices.DeleteFunc(s.waiting, func(r Reattribution) bool {
		if r.Activity == id {
			mine = append(mine, r)
			return true
		}
		return false
	})
	for _, r := range mine {
		s.reattribute(r)
	}
}

// replaceAgent replaces a known agent activity with a, reporting whether it
// did.
func (s *State) replaceAgent(a Activity) bool {
	if a.Type != ActivityAgent {
		return false
	}
	for i := range s.Activities {
		if s.Activities[i].ID == a.ID {
			s.Activities[i] = a
			return true
		}
	}
	return false
}

func keepLoaded(old, cur Diff) Diff {
	if cur.Lazy && !old.Lazy && (len(old.Hunks) > 0 || old.Unavailable != "") {
		return old
	}
	return cur
}
