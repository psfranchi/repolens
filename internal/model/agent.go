package model

import (
	"sort"
	"time"
)

// TurnState says how an agent turn ended, or that it is still running.
type TurnState string

// Turn states as shown on the timeline.
const (
	TurnRunning     TurnState = "running"
	TurnDone        TurnState = "done"
	TurnFailed      TurnState = "failed"
	TurnInterrupted TurnState = "interrupted"
	TurnUnknown     TurnState = "unknown" // the session ended with the turn open
)

// Interaction is one agent turn: a prompt and everything the agent did
// until it stopped. Prompt and Response are empty unless the repository
// opted in to storing agent text.
type Interaction struct {
	ID        string // InteractionID(provider, session, turn key)
	Provider  Source
	SessionID string // provider session id
	Seq       int    // turn number in its session, from 1
	// Continuation: the agent resumed on its own (after background work),
	// not a prompt the user typed.
	Continuation bool
	// Agent is the main agent's type (e.g. a role started with --agent);
	// Subagents the types of subagents it ran, in first-seen order.
	Agent     string
	Subagents []string
	// Model is the model the turn ran on as the provider named it
	// ("claude-sonnet-4-5", "gpt-5.2", "qwen3:32b"), else the session's
	// latest; empty when unknown.
	Model      string
	State      TurnState
	Start, End time.Time // End zero while running
	Prompt     string
	Response   string
	Tools      []ToolCall
	Reported   []ReportedFile // files the agent reported changing, deduplicated by worktree and path
	// Runs are the subagents the turn ran, in first-seen order.
	Runs []SubagentRun
}

// SubagentRun is one subagent inside a turn: its id and type, its first
// and last event, and whether it reported stopping.
type SubagentRun struct {
	ID, Type   string
	Start, End time.Time
	Stopped    bool
}

// Run returns the turn's subagent run with the given id.
func (it Interaction) Run(id string) (SubagentRun, bool) {
	for _, r := range it.Runs {
		if r.ID == id {
			return r, true
		}
	}
	return SubagentRun{}, false
}

// ToolCall is one tool the agent ran in a turn. Summary is short and
// redacted (a truncated shell command); file contents are never kept.
type ToolCall struct {
	At       time.Time
	Tool     string
	Summary  string
	Status   string // completed, failed, interrupted or empty
	ExitCode *int
	Agent    string // subagent type when a subagent ran it
	AgentID  string // subagent id when a subagent ran it (Interaction.Runs)
	Paths    []ReportedFile
	GitOp    GitOp // the most severe git operation of a shell command; zero for none
	// LocalLLM is the call to a model running on this machine the tool
	// made (an `ollama run`, a request to Ollama's local port, an Ollama
	// MCP tool); zero for none.
	LocalLLM LocalLLM
}

// LocalLLM names a local model call: its provider from a fixed vocabulary
// ("ollama") and the model when the call named it literally. Prompts,
// request bodies and URLs are never kept.
type LocalLLM struct {
	Provider string `json:"provider"`
	Model    string `json:"model,omitempty"`
}

// GitClass is what a git operation does to work and history, by effect:
// can it lose work or change existing commits (rewrite, discard), else
// does it add or share commits (history), else plain.
type GitClass string

// Git operation classes, least severe first.
const (
	GitPlain   GitClass = "plain"   // stages, switches, fetches, stashes, reads
	GitHistory GitClass = "history" // adds or shares commits: commit, merge, tag, push, pull
	GitRewrite GitClass = "rewrite" // changes existing commits: amend, rebase, reset, force push
	GitDiscard GitClass = "discard" // can lose work: reset --hard, checkout/restore of paths, clean, stash drop, branch -d
)

// Severity orders classes: 0 none, 1 plain, 2 history, 3 rewrite, 4
// discard (lost work outranks changed commits).
func (c GitClass) Severity() int {
	switch c {
	case GitPlain:
		return 1
	case GitHistory:
		return 2
	case GitRewrite:
		return 3
	case GitDiscard:
		return 4
	}
	return 0
}

// GitOp is a git operation a shell command runs: its subcommand ("push",
// "reset", "pr merge" for gh) from a fixed vocabulary, and its class.
type GitOp struct {
	Verb  string   `json:"verb"`
	Class GitClass `json:"class"`
}

// ReportedFile is one file an agent reported changing. Worktree is empty
// when no monitored checkout contains it (Path is then absolute).
type ReportedFile struct {
	Worktree string
	Path     string
	Op       string // add, update, delete or rename
	From     string // rename source
	Excluded bool   // matches the snapshot exclusions: content never shown
}

// InteractionID builds the stable ID of an agent turn.
func InteractionID(provider Source, session, turnKey string) string {
	return string(provider) + "/" + session + "/" + turnKey
}

// AdapterHealth is what one agent event source delivered: Client is
// "claude", "codex", "codex-exec" or "spool" (the ingest spool itself).
type AdapterHealth struct {
	Client    string
	LastEvent time.Time // zero: never
	Events    int64
	Unknown   int64 // unreadable or unattachable events
	Drops     int64 // spool lines dropped (spool full)
	Errors    int64
}

// AgentHealth is a live message: the current adapter health, by client.
type AgentHealth []AdapterHealth

// Interaction returns the agent turn with the given ID.
func (s *State) Interaction(id string) (Interaction, bool) {
	it, ok := s.Interactions[id]
	return it, ok
}

// ActivityInteractions returns the turns an activity happened during, in
// the activity's order; turns not loaded are skipped.
func (s *State) ActivityInteractions(a Activity) []Interaction {
	var out []Interaction
	for _, id := range a.Turns {
		if it, ok := s.Interactions[id]; ok {
			out = append(out, it)
		}
	}
	return out
}

// TurnActivities returns the activities linked to an interaction, oldest
// first.
func (s *State) TurnActivities(id string) []Activity {
	var out []Activity
	for _, a := range s.Activities {
		for _, t := range a.Turns {
			if t == id {
				out = append(out, a)
				break
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].End.Before(out[j].End) })
	return out
}

// Sessions counts the distinct agent sessions of an activity's turns; a
// turn not loaded counts as its own session.
func (s *State) Sessions(a Activity) int {
	seen := map[string]bool{}
	for _, id := range a.Turns {
		key := id
		if it, ok := s.Interactions[id]; ok {
			key = string(it.Provider) + "/" + it.SessionID
		}
		seen[key] = true
	}
	return len(seen)
}

// Reported reports whether one of the activity's turns reported changing
// path in the activity's worktree.
func (s *State) Reported(a Activity, path string) bool {
	for _, it := range s.ActivityInteractions(a) {
		for _, f := range it.Reported {
			if f.Worktree == a.Worktree && f.Path == path {
				return true
			}
		}
	}
	return false
}

func mergeTurns(cur, add []string) []string {
	for _, t := range add {
		if !contains(cur, t) {
			cur = append(cur, t)
		}
	}
	return cur
}
