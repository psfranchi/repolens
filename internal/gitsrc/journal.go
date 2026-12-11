package gitsrc

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/psfranchi/repolens/internal/model"
)

// Journal persists what the collector observes and gives it back after a
// restart. The store implements it; nopJournal keeps nothing (tests, and
// sessions without history). Calls come from several worktree loops at
// once.
type Journal interface {
	// Enroll returns the persisted identity and tracker state of the
	// checkout w (its ID is the WorktreeID of its path) in repo.
	Enroll(ctx context.Context, repo Repo, w model.Worktree) (Resume, error)
	// Record writes one poll's observations in one transaction.
	Record(ctx context.Context, b Batch) error
	// Heartbeat notes that the worktree is still being monitored.
	Heartbeat(ctx context.Context, worktree string) error
	// Retire marks the worktree's checkout gone: the path's next
	// enrollment is a new generation.
	Retire(ctx context.Context, worktree string) error
	// KnownGitBlobs returns which of the git blob OIDs already have stored
	// content in the worktree's repository.
	KnownGitBlobs(ctx context.Context, worktree string, oids []string) (map[string]bool, error)
	// Snapshot returns what was stored of a version; ok is false when the
	// version is unknown.
	Snapshot(ctx context.Context, versionID string) (stored StoredVersion, ok bool, err error)
	// Blob returns stored content by hash.
	Blob(ctx context.Context, hash string) ([]byte, error)
}

// ErrRecorded wraps an error Record returns after its batch committed
// (follow-up work such as the snapshot budget failed): the batch must not
// be written again.
var ErrRecorded = errors.New("history saved")

// Resume is a checkout's persisted state at enrollment.
type Resume struct {
	ID    string // model worktree ID of this generation
	First bool   // nothing recorded yet: startup semantics, backfill
	New   bool   // see model.Worktree.New
	// The rest is set when First is false.
	Head         HeadState
	Paths        []PathState                  // dirty paths at the last recorded poll, path order
	Seq          map[string]int               // last version number of every path ever versioned
	Latest       map[string]model.FileVersion // latest version of each dirty path
	DirtyAtStart []string                     // paths still on their first-enrollment version
	Acts         int                          // highest activity number recorded
	LastSeen     time.Time                    // end of the last monitored stretch; zero if none
}

// HeadState is a checkout's HEAD as last recorded.
type HeadState struct {
	OID      string // full SHA, empty when unborn
	Branch   string
	Detached bool
	Unborn   bool
}

// PathState is one dirty path as last recorded: its status record and
// fingerprint. Work is empty when the content identity was not persisted
// (excluded paths): Stat stands in for it.
type PathState struct {
	model.FileStatus
	AlsoUntracked bool
	HeadOID       string
	IndexOID      string
	Stat          string
	Work          string
	Seq           int
	Latest        string // version ID
}

// Batch is everything one poll observed, written in one transaction.
type Batch struct {
	Worktree string
	At       time.Time
	// Since is the previous poll of the worktree (zero: none): the
	// batch's observations changed after it.
	Since        time.Time
	Head         *HeadState
	Paths        []PathState // dirty paths whose fingerprint changed
	Gone         []string    // paths no longer dirty
	Versions     []VersionRecord
	Observations []Observation
	Commits      []CommitRecord
}

// Empty reports whether the batch writes nothing.
func (b Batch) Empty() bool {
	return b.Head == nil && len(b.Paths)+len(b.Gone)+len(b.Versions)+len(b.Observations)+len(b.Commits) == 0
}

// Snapshot outcomes stored with a version.
const (
	SnapStored   = "stored"
	SnapExcluded = "excluded"
	SnapBinary   = "binary"
	SnapTooLarge = "too_large"
	SnapEvicted  = "evicted"
	SnapAbsent   = "absent" // no working file
	SnapNone     = "none"   // not captured (symlink, changed while reading, ...)
)

// VersionRecord is a new version (New) or a state change of a recorded one.
type VersionRecord struct {
	Version   model.FileVersion
	New       bool
	AtStartup bool
	Resumed   bool
	X, Y      byte
	Untracked bool // untracked file, or one kept next to a staged deletion
	HeadOID   string
	IndexOID  string
	Snapshot  string // outcome for the working file (index side when there is none)
	Size      int64
	Work      []byte // working content to store; nil when not stored
	Index     []byte // index content to store; nil when not read this poll
	// IndexStored: Index is nil but the index blob is already stored
	// (KnownGitBlobs).
	IndexStored bool
}

// Observation kinds as stored.
const (
	KindSave    = "save"
	KindStage   = "stage"
	KindCommit  = "commit"
	KindHead    = "head"
	KindStartup = "startup"
	KindGap     = "gap"
	KindResume  = "resume"
)

// Observation is one recorded activity.
type Observation struct {
	Activity model.Activity
	Kind     string
}

// CommitRecord is a commit seen in a worktree.
type CommitRecord struct {
	OID        string // full SHA
	Subject    string
	Author     string
	Time       time.Time
	Parents    []string // full SHAs
	Files      []string
	Activity   string // activity ID announcing it
	Backfilled bool
	Seen       bool
	Rewritten  bool
}

// StoredVersion is what history holds of one version.
type StoredVersion struct {
	ID         string
	Worktree   string
	Path       string
	OrigPath   string
	Seq        int
	ObservedAt time.Time
	State      model.CommitState
	X, Y       byte
	Untracked  bool
	HeadOID    string
	IndexOID   string
	WorkHash   string
	IndexHash  string
	Snapshot   string
	Size       int64
	CommitSHA  string // short SHA, committed versions
	From, To   string // comparison labels
}

// Model is the version as the UI shows it, its diffs not loaded yet. The
// stored X and Y follow the version record: Y is '?' when an untracked
// file sits at the path.
func (v StoredVersion) Model() model.FileVersion {
	fv := model.FileVersion{ID: v.ID, Worktree: v.Worktree, Path: v.Path, Seq: v.Seq, ObservedAt: v.ObservedAt,
		From: v.From, To: v.To, State: v.State, CommitSHA: v.CommitSHA, OrigPath: v.OrigPath, Snapshot: v.Snapshot}
	lazy := model.Diff{Lazy: true}
	switch {
	case v.X == '?':
		fv.Diff = lazy
	case v.Y == '?':
		fv.StagedDiff, fv.Diff, fv.WorkingUntracked = lazy, lazy, true
	case isConflict(v.X, v.Y) || v.X == '.':
		fv.Diff = lazy
	case v.Y == '.':
		fv.StagedDiff = lazy
	default:
		fv.StagedDiff, fv.Diff = lazy, lazy
	}
	return fv
}

// nopJournal records nothing. It numbers generations in memory, so a path
// re-registered in one session still gets a fresh ID.
type nopJournal struct {
	mu   sync.Mutex
	regs map[string]int
}

func (j *nopJournal) Enroll(_ context.Context, _ Repo, w model.Worktree) (Resume, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.regs == nil {
		j.regs = map[string]int{}
	}
	j.regs[w.ID]++
	id := w.ID
	if n := j.regs[w.ID]; n > 1 {
		id = fmt.Sprintf("%s\x00%d", w.ID, n)
	}
	return Resume{ID: id, First: true}, nil
}

func (*nopJournal) Record(context.Context, Batch) error     { return nil }
func (*nopJournal) Heartbeat(context.Context, string) error { return nil }
func (*nopJournal) Retire(context.Context, string) error    { return nil }
func (*nopJournal) Blob(context.Context, string) ([]byte, error) {
	return nil, errors.New("no history")
}
func (*nopJournal) KnownGitBlobs(context.Context, string, []string) (map[string]bool, error) {
	return nil, nil
}
func (*nopJournal) Snapshot(context.Context, string) (StoredVersion, bool, error) {
	return StoredVersion{}, false, nil
}
