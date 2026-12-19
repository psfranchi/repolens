// Package agent turns coding-agent activity (Claude Code hooks, Codex
// hooks, Codex exec JSON lines) into sanitized Events, and carries them
// from the `repolens ingest` hook command to the monitor through an
// append-only spool.
//
// Parsers never fail: a payload they cannot read becomes a KindUnknown
// event, so the monitor can count it without losing anything else. File
// contents, edit strings, patch bodies and command output are dropped at
// parse time; commands are truncated and redacted; prompt and response
// text is kept only when the caller asks for it.
//
// The package imports only model, snapshot and the standard library.
package agent

import (
	"time"

	"github.com/psfranchi/repolens/internal/model"
)

// Provider is the agent that produced an event.
type Provider string

const (
	Claude Provider = "claude"
	Codex  Provider = "codex"
)

// Kind is what an event marks in a session.
type Kind string

const (
	KindSessionStart  Kind = "session_start"
	KindSessionEnd    Kind = "session_end"
	KindPrompt        Kind = "prompt"
	KindTool          Kind = "tool"
	KindSubagentStart Kind = "subagent_start"
	KindSubagentStop  Kind = "subagent_stop"
	KindStop          Kind = "stop"
	KindStopFailure   Kind = "stop_failure"
	KindInterrupt     Kind = "interrupt"
	KindUnknown       Kind = "unknown" // unreadable or not one RepoLens uses
)

// Status is how a tool call or turn ended.
type Status string

const (
	StatusCompleted   Status = "completed"
	StatusFailed      Status = "failed"
	StatusInterrupted Status = "interrupted"
	StatusUnknown     Status = "unknown"
)

// Op is what the agent reported doing to a file.
type Op string

const (
	OpAdd    Op = "add"
	OpUpdate Op = "update"
	OpDelete Op = "delete"
	OpRename Op = "rename" // From is the old path
)

// PathChange is one file an agent reported changing. Path is absolute.
type PathChange struct {
	Path string `json:"path"`
	Op   Op     `json:"op"`
	From string `json:"from,omitempty"` // OpRename: the old absolute path
	// Excluded: the path matches the snapshot exclusions; it is recorded
	// but its content is never shown.
	Excluded bool `json:"excluded,omitempty"`
}

// Event is one sanitized agent event.
type Event struct {
	Provider  Provider `json:"provider"`
	SessionID string   `json:"session_id,omitempty"`
	// TurnKey identifies the user turn inside the session: Claude
	// prompt_id, Codex turn_id, or for an exec stream
	// "<thread>#<invocation>#<seq>" (see NewCodexExecStream).
	TurnKey string `json:"turn_key,omitempty"`
	// Continuation: a prompt the agent made itself (Claude
	// <task-notification> after a background subagent), not user input.
	Continuation bool   `json:"continuation,omitempty"`
	Kind         Kind   `json:"kind"`
	Name         string `json:"name,omitempty"` // provider event name, e.g. "PostToolUse"
	Tool         string `json:"tool,omitempty"`
	ToolUseID    string `json:"tool_use_id,omitempty"`
	AgentID      string `json:"agent_id,omitempty"` // set inside a subagent
	AgentType    string `json:"agent_type,omitempty"`
	// Launched is the subagent an Agent tool call started (Claude
	// tool_response.agentId): its later events belong to this turn.
	Launched string `json:"launched,omitempty"`
	Status   Status `json:"status,omitempty"`
	// Summary is short and redacted: a truncated shell command, an end
	// reason or an error.
	Summary string       `json:"summary,omitempty"`
	Paths   []PathChange `json:"paths,omitempty"`
	// Dirs and NewWorktrees are the directories a shell command worked in
	// and the checkouts it created (see ShellDirs), read from the raw
	// command; absolute. They tie the session to those checkouts.
	Dirs         []string      `json:"dirs,omitempty"`
	NewWorktrees []WorktreeAdd `json:"new_worktrees,omitempty"`
	Cwd          string        `json:"cwd,omitempty"`
	RecvAt       time.Time     `json:"recv_at"`
	Duration     int64         `json:"duration_ms,omitempty"` // provider-reported; start ≈ RecvAt − Duration
	ExitCode     *int          `json:"exit_code,omitempty"`   // shell commands, when known
	// GitCommit: the shell command runs `git … commit` (read before the
	// summary, which may be the agent's description instead).
	GitCommit bool `json:"git_commit,omitempty"`
	// GitOp is the shell command's most severe git operation (see GitOps),
	// read from the raw command; zero when it runs none.
	GitOp model.GitOp `json:"git_op,omitzero"`
	// LocalLLM is the local model call a tool made (see LocalLLMCall,
	// LocalLLMTool); zero when none.
	LocalLLM model.LocalLLM `json:"local_llm,omitzero"`
	// Model is the model the session runs on, when the provider says (a
	// valid ModelName): Codex hooks on every event, Claude on SessionStart
	// and, read by ingest from the session transcript, on Stop.
	Model string `json:"model,omitempty"`
	// Background lists subagents/tasks still running at a Stop: the turn's
	// window stays open until they stop.
	Background []string `json:"background,omitempty"`
	// Prompt and Response are stored only when the repository opted in to
	// agent text (Options.Text); redacted and capped.
	Prompt   string `json:"prompt,omitempty"`
	Response string `json:"response,omitempty"`
}

// Start estimates when the event's work started from its duration.
func (e Event) Start() time.Time {
	return e.RecvAt.Add(-time.Duration(e.Duration) * time.Millisecond)
}

// StreamParser reads a line-oriented event stream (Codex exec --json),
// one line at a time, and finishes at end of input. It never fails:
// unreadable lines become KindUnknown events.
type StreamParser interface {
	Line(line []byte, recv time.Time) []Event
	End(recv time.Time) []Event
}
