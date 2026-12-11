package agent

import "unicode/utf8"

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
func validRecord(r Record) bool {
	e := r.Event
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
		return false
	}
	if len(e.Dirs)+len(e.NewWorktrees) > maxDirs {
		return false
	}
	for _, d := range e.Dirs {
		if d == "" || len(d) > maxPath {
			return false
		}
	}
	for _, a := range e.NewWorktrees {
		if a.Path == "" || len(a.Path) > maxPath || len(a.From) > maxPath {
			return false
		}
	}
	for _, p := range e.Paths {
		if !validOp[p.Op] || p.Path == "" || len(p.Path) > maxPath || len(p.From) > maxPath {
			return false
		}
	}
	return true
}
