package model

import "fmt"

// FileStatus is one path in a checkout's git status. X and Y are the porcelain
// v2 index and working-tree status letters ('.' = unchanged); untracked paths
// have X and Y '?'.
type FileStatus struct {
	Path      string
	OrigPath  string // rename or copy source
	X, Y      byte
	Untracked bool
	Conflict  bool
}

// StatusCounts counts the checkout's paths by kind. A partially staged path
// counts as both staged and unstaged.
func (w Worktree) StatusCounts() (staged, unstaged, untracked, conflicted int) {
	for _, f := range w.Status {
		switch {
		case f.Conflict:
			conflicted++
		case f.Untracked:
			untracked++
		default:
			if f.X != '.' {
				staged++
			}
			if f.Y != '.' {
				unstaged++
			}
		}
	}
	return staged, unstaged, untracked, conflicted
}

// Update is one live change to a worktree: its new header and status, plus
// the events (versions, commits, activities) observed since the last one.
type Update struct {
	Worktree Worktree
	Removed  bool // the checkout is gone; Worktree.ID names it
	Events   []Event
}

// ApplyUpdate upserts the update's worktree (new projects and worktrees are
// appended in arrival order), or removes it, then applies its events.
// DirtyAtStart and UnseenCommits are kept when the update leaves them empty:
// the source reports them once, the reader consumes them.
func (s *State) ApplyUpdate(u Update) {
	if u.Removed {
		s.removeWorktree(u.Worktree.ID)
		return
	}
	nw := u.Worktree
	if w, ok := s.Worktree(nw.ID); ok {
		if len(nw.DirtyAtStart) == 0 {
			nw.DirtyAtStart = w.DirtyAtStart
		}
		if len(nw.UnseenCommits) == 0 {
			nw.UnseenCommits = w.UnseenCommits
		}
		*w = nw
	} else {
		p := s.project(nw.Project)
		p.Worktrees = append(p.Worktrees, nw)
	}
	for _, e := range u.Events {
		s.Apply(e)
	}
}

// project returns the named project, appending it when missing.
func (s *State) project(name string) *Project {
	for i := range s.Projects {
		if s.Projects[i].Name == name {
			return &s.Projects[i]
		}
	}
	s.Projects = append(s.Projects, Project{Name: name})
	return &s.Projects[len(s.Projects)-1]
}

// removeWorktree drops a worktree, and its project when it was the last one.
func (s *State) removeWorktree(id string) {
	for pi := range s.Projects {
		p := &s.Projects[pi]
		for wi := range p.Worktrees {
			if p.Worktrees[wi].ID != id {
				continue
			}
			p.Worktrees = append(p.Worktrees[:wi:wi], p.Worktrees[wi+1:]...)
			if len(p.Worktrees) == 0 {
				s.Projects = append(s.Projects[:pi:pi], s.Projects[pi+1:]...)
			}
			return
		}
	}
}

// SetVersionDiff stores a loaded diff of a version: the staged (HEAD → index)
// side or the unstaged one.
func (s *State) SetVersionDiff(id string, staged bool, d Diff) {
	v, ok := s.Versions[id]
	if !ok {
		return
	}
	if staged {
		v.StagedDiff = d
	} else {
		v.Diff = d
	}
	s.Versions[id] = v
}

// SetCommitFileDiff stores the loaded patch of one file of a commit.
func (s *State) SetCommitFileDiff(sha, path string, d Diff) {
	c, ok := s.Commits[sha]
	if !ok {
		return
	}
	for i := range c.Files {
		if c.Files[i].Path == path {
			c.Files[i].Diff = d
		}
	}
	s.Commits[sha] = c
}

// DiffSide says which comparison a lazy diff asks for.
type DiffSide int

// Diff sides a source can load.
const (
	SideUnstaged  DiffSide = iota // index → working tree
	SideStaged                    // HEAD → index
	SideUntracked                 // nothing → working tree
	SideCommit                    // first parent → commit
	SidePrior                     // an earlier version's working file → this one's
)

// DiffRequest asks a live source for one lazy diff.
type DiffRequest struct {
	Worktree   string
	Path       string
	OrigPath   string // rename source, staged side only
	Commit     string // SideCommit only
	Side       DiffSide
	VersionSeq int    // the version asking; a newer one supersedes it
	VersionID  string // the version asking: its stored snapshot, when there is one
	Base       string // SidePrior: the version ID compared against
}

// Notice is a message for the status line, e.g. a history write failure.
type Notice struct{ Text string }

// VersionID builds the ID of the seq-th version of a path in a worktree.
func VersionID(worktree, path string, seq int) string {
	return fmt.Sprintf("%s/%s@v%d", worktree, path, seq)
}
