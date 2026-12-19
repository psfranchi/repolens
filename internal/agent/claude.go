package agent

import (
	"encoding/json"
	"strings"
	"time"
)

// claudePayload is the subset of a Claude Code hook payload RepoLens
// reads (docs/research/agent-hooks.md). tool_input and tool_response are
// decoded only into the fields below: contents never leave the parser.
type claudePayload struct {
	SessionID    string          `json:"session_id"`
	Cwd          string          `json:"cwd"`
	Event        string          `json:"hook_event_name"`
	PromptID     string          `json:"prompt_id"`
	AgentID      string          `json:"agent_id"`
	AgentType    string          `json:"agent_type"`
	ToolName     string          `json:"tool_name"`
	ToolUseID    string          `json:"tool_use_id"`
	ToolInput    json.RawMessage `json:"tool_input"`
	ToolResponse json.RawMessage `json:"tool_response"`
	DurationMS   int64           `json:"duration_ms"`
	Error        any             `json:"error"`
	IsInterrupt  bool            `json:"is_interrupt"`
	Prompt       string          `json:"prompt"`
	LastMessage  string          `json:"last_assistant_message"`
	Reason       string          `json:"reason"`
	Background   json.RawMessage `json:"background_tasks"` // decoded leniently
	Model        json.RawMessage `json:"model"`            // SessionStart (interactive); decoded leniently
}

type claudeToolInput struct {
	FilePath     string `json:"file_path"`
	NotebookPath string `json:"notebook_path"`
	Command      string `json:"command"`
	Description  string `json:"description"` // Bash: Claude's own one-line description
	Model        string `json:"model"`       // an Ollama MCP tool's model (LocalLLMTool)
}

type claudeToolResponse struct {
	Type    string `json:"type"`    // Write: "create" or "update"
	AgentID string `json:"agentId"` // Agent: the subagent it started
}

// taskNotification starts the prompt Claude Code submits itself when a
// background subagent finishes.
const taskNotification = "<task-notification>"

// agentMessage starts the prompt Claude Code submits itself when another
// session (a subagent's hand-back) sends the main agent a message; the
// message follows in an <agent-message> envelope.
const agentMessage = "Another Claude session sent a message:"

// agentMade reports a prompt Claude Code submitted itself rather than the
// user typing it.
func agentMade(prompt string) bool {
	p := strings.TrimSpace(prompt)
	if strings.HasPrefix(p, taskNotification) {
		return true
	}
	rest, ok := strings.CutPrefix(p, agentMessage)
	return ok && strings.HasPrefix(strings.TrimSpace(rest), "<agent-message")
}

// ParseClaude reads one Claude Code hook payload received at recv.
func ParseClaude(raw []byte, recv time.Time, opt Options) Event {
	return cleanEvent(parseClaude(raw, recv, opt))
}

func parseClaude(raw []byte, recv time.Time, opt Options) Event {
	ev := Event{Provider: Claude, Kind: KindUnknown, RecvAt: recv}
	var p claudePayload
	if err := json.Unmarshal(raw, &p); err != nil {
		ev.Status = StatusUnknown
		return ev
	}
	ev.SessionID, ev.Name, ev.TurnKey = p.SessionID, p.Event, p.PromptID
	ev.Cwd = absPath(p.Cwd, "")
	ev.AgentID, ev.AgentType = p.AgentID, p.AgentType
	ev.Model = rawModel(p.Model)
	switch p.Event {
	case "SessionStart":
		ev.Kind = KindSessionStart
	case "SessionEnd":
		ev.Kind, ev.Summary = KindSessionEnd, Command(p.Reason)
	case "UserPromptSubmit":
		ev.Kind = KindPrompt
		if agentMade(p.Prompt) {
			ev.Continuation = true // agent-made: never user text
		} else if opt.Text {
			ev.Prompt = Text(p.Prompt)
		}
	case "PostToolUse", "PostToolUseFailure":
		ev.Kind, ev.Tool, ev.ToolUseID, ev.Duration = KindTool, p.ToolName, p.ToolUseID, p.DurationMS
		claudeTool(&ev, p, opt)
	case "SubagentStart":
		ev.Kind = KindSubagentStart
	case "SubagentStop":
		ev.Kind, ev.Status = KindSubagentStop, StatusCompleted
	case "Stop":
		ev.Kind, ev.Status = KindStop, StatusCompleted
		ev.Background = runningTasks(p.Background)
		if opt.Text {
			ev.Response = Text(p.LastMessage)
		}
	case "StopFailure":
		ev.Kind, ev.Status, ev.Summary = KindStopFailure, StatusFailed, errorText(p.Error)
	case "Interrupt":
		ev.Kind, ev.Status = KindInterrupt, StatusInterrupted
	}
	if ev.SessionID == "" {
		ev.Kind = KindUnknown // nothing to attach it to
	}
	return ev
}

// claudeTool fills a tool event: status, a command summary and the files
// a file tool reported changing (on success only).
func claudeTool(ev *Event, p claudePayload, opt Options) {
	var in claudeToolInput
	_ = json.Unmarshal(p.ToolInput, &in) // absent or odd input: no paths, no summary
	if in.Command != "" {
		ev.Summary, ev.GitCommit = ShellSummary(in.Command, ev.Cwd), gitCommit.MatchString(scanPrefix(in.Command))
		ev.Dirs, ev.NewWorktrees = ShellDirs(in.Command, ev.Cwd)
		ev.GitOp = GitOps(in.Command, ev.Cwd)
		ev.LocalLLM = LocalLLMCall(in.Command)
	}
	if l := LocalLLMTool(p.ToolName, in.Model); l.Provider != "" {
		ev.LocalLLM = l
	}
	if in.Description != "" {
		ev.Summary = Description(in.Description, ev.Cwd)
	}
	if p.Event == "PostToolUseFailure" {
		ev.Status = StatusFailed
		if p.IsInterrupt {
			ev.Status = StatusInterrupted
		}
		if ev.Summary == "" {
			ev.Summary = errorText(p.Error)
		}
		return
	}
	ev.Status = StatusCompleted
	switch p.ToolName {
	case "Write":
		var resp claudeToolResponse
		_ = json.Unmarshal(p.ToolResponse, &resp)
		op := OpUpdate
		if resp.Type == "create" {
			op = OpAdd
		}
		addPath(ev, in.FilePath, op, opt)
	case "Edit", "MultiEdit":
		addPath(ev, in.FilePath, OpUpdate, opt)
	case "NotebookEdit":
		addPath(ev, in.NotebookPath, OpUpdate, opt)
	case "Agent", "Task":
		var resp claudeToolResponse
		_ = json.Unmarshal(p.ToolResponse, &resp)
		ev.Launched = resp.AgentID
	}
}

func addPath(ev *Event, p string, op Op, opt Options) {
	if p = absPath(p, ev.Cwd); p != "" {
		ev.Paths = append(ev.Paths, change(p, "", op, opt))
	}
}

// runningTasks lists the ids of background subagents still running; an
// unreadable list is empty. Other background work (a shell started in the
// background) never sends a SubagentStop, so no turn waits for it.
func runningTasks(raw json.RawMessage) []string {
	var tasks []struct {
		ID     string `json:"id"`
		Type   string `json:"type"`
		Status string `json:"status"`
	}
	_ = json.Unmarshal(raw, &tasks)
	var ids []string
	for _, t := range tasks {
		subagent := t.Type == "" || strings.Contains(t.Type, "agent")
		if t.ID != "" && subagent && (t.Status == "running" || t.Status == "") {
			ids = append(ids, t.ID)
		}
	}
	return ids
}

// errorText summarizes an error field (a string, or a JSON value): its
// first line, redacted, at most MaxError runes. Tool errors may echo
// file content or tool input; the first line is the message.
func errorText(v any) string {
	switch e := v.(type) {
	case nil:
		return ""
	case string:
		return truncateRunes(Command(e), MaxError)
	default:
		b, _ := json.Marshal(e)
		return truncateRunes(Command(string(b)), MaxError)
	}
}
