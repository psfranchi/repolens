package agent

import (
	"path/filepath"
	"unicode/utf8"

	"github.com/psfranchi/repolens/internal/model"
)

// Bounds a spooled record must keep; parsers stay well inside them.
const (
	maxIdent = 512  // bytes of an id, name, tool or agent type
	maxPath  = 4096 // bytes of a path or cwd
)

var (
	validClients  = map[string]bool{"claude": true, "codex": true, "codex-exec": true}
	validProvider = map[Provider]bool{Claude: true, Codex: true}
	validKind     = map[Kind]bool{KindSessionStart: true, KindSessionEnd: true, KindPrompt: true,
		KindTool: true, KindSubagentStart: true, KindSubagentStop: true, KindStop: true,
		KindStopFailure: true, KindInterrupt: true, KindUnknown: true}
	validStatus = map[Status]bool{"": true, StatusCompleted: true, StatusFailed: true,
		StatusInterrupted: true, StatusUnknown: true}
	validOp = map[Op]bool{OpAdd: true, OpUpdate: true, OpDelete: true, OpRename: true}
)

// validRecord: every value is one a parser can produce. The spool is
// writable by any same-user process, so a forged line must not reach the
// store (where it could fail the batch) with values the UI never expects.
// Fields a newer version may fill differently degrade instead of failing
// the record (an upgrade leaves an older monitor draining its events): an
// unknown git operation becomes none, an invalid local model call or model
// name is dropped (see degradeLocalLLM), shell directories that are not
// absolute and clean are dropped, the rest cut to maxDirs.
func validRecord(r *Record) bool {
	e := &r.Event
	if !validClients[r.Client] || !validProvider[e.Provider] || !validKind[e.Kind] || !validStatus[e.Status] {
		return false
	}
	for _, id := range []string{e.SessionID, e.TurnKey, e.Name, e.Tool, e.ToolUseID, e.AgentID, e.AgentType, e.Launched} {
		if len(id) > maxIdent {
			return false
		}
	}
	if len(e.Cwd) > maxPath || utf8.RuneCountInString(e.Summary) > MaxCommand ||
		len(e.Prompt) > MaxText || len(e.Response) > MaxText {
		return false
	}
	for _, b := range e.Background {
		if len(b) > maxIdent {
			return false
		}
	}
	if !ValidGitOp(e.GitOp) {
		e.GitOp = model.GitOp{}
	}
	e.LocalLLM = degradeLocalLLM(e.LocalLLM)
	if !ValidModelName(e.Model) {
		e.Model = ""
	}
	degradeDirs(e)
	for _, p := range e.Paths {
		if !validOp[p.Op] || p.Path == "" || len(p.Path) > maxPath || len(p.From) > maxPath {
			return false
		}
	}
	return true
}

// degradeDirs keeps e's shell directories and new worktrees that are
// absolute, clean paths within maxPath (a worktree's From may be empty),
// at most maxDirs in all, directories first.
func degradeDirs(e *Event) {
	var dirs []string
	for _, d := range e.Dirs {
		if len(dirs) < maxDirs && cleanAbs(d) {
			dirs = append(dirs, d)
		}
	}
	var adds []WorktreeAdd
	for _, a := range e.NewWorktrees {
		if len(dirs)+len(adds) < maxDirs && cleanAbs(a.Path) && (a.From == "" || cleanAbs(a.From)) {
			adds = append(adds, a)
		}
	}
	e.Dirs, e.NewWorktrees = dirs, adds
}

// cleanAbs reports an absolute, clean path within maxPath.
func cleanAbs(p string) bool {
	return p != "" && len(p) <= maxPath && filepath.IsAbs(p) && filepath.Clean(p) == p
}
