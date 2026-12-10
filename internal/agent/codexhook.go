package agent

import (
	"encoding/json"
	"strings"
	"time"
)

// codexPayload is the subset of a Codex hook payload RepoLens reads. The
// fields come from the Codex 0.175 docs (docs/research/agent-hooks.md);
// no real capture yet.
type codexPayload struct {
	SessionID    string          `json:"session_id"`
	TurnID       string          `json:"turn_id"`
	Cwd          string          `json:"cwd"`
	Event        string          `json:"hook_event_name"`
	AgentID      string          `json:"agent_id"`
	AgentType    string          `json:"agent_type"`
	ToolName     string          `json:"tool_name"`
	ToolUseID    string          `json:"tool_use_id"`
	ToolInput    json.RawMessage `json:"tool_input"`
	ToolResponse json.RawMessage `json:"tool_response"`
	Prompt       string          `json:"prompt"`
	LastMessage  string          `json:"last_assistant_message"`
	Reason       string          `json:"reason"`
}

// ParseCodexHook reads one Codex hook payload received at recv.
func ParseCodexHook(raw []byte, recv time.Time, opt Options) Event {
	ev := Event{Provider: Codex, Kind: KindUnknown, RecvAt: recv}
	var p codexPayload
	if err := json.Unmarshal(raw, &p); err != nil {
		ev.Status = StatusUnknown
		return ev
	}
	ev.SessionID, ev.Name, ev.TurnKey = p.SessionID, p.Event, p.TurnID
	ev.Cwd = absPath(p.Cwd, "")
	ev.AgentID, ev.AgentType = p.AgentID, p.AgentType
	switch p.Event {
	case "SessionStart":
		ev.Kind = KindSessionStart
	case "SessionEnd":
		ev.Kind, ev.Summary = KindSessionEnd, Command(p.Reason)
	case "UserPromptSubmit":
		ev.Kind = KindPrompt
		if opt.Text {
			ev.Prompt = Text(p.Prompt)
		}
	case "PostToolUse":
		ev.Kind, ev.Tool, ev.ToolUseID, ev.Status = KindTool, p.ToolName, p.ToolUseID, StatusCompleted
		codexTool(&ev, p, opt)
	case "SubagentStart":
		ev.Kind = KindSubagentStart
	case "SubagentStop":
		ev.Kind, ev.Status = KindSubagentStop, StatusCompleted
	case "Stop":
		ev.Kind, ev.Status = KindStop, StatusCompleted
		if opt.Text {
			ev.Response = Text(p.LastMessage)
		}
	case "Interrupt":
		ev.Kind, ev.Status = KindInterrupt, StatusInterrupted
	}
	if ev.SessionID == "" {
		ev.Kind = KindUnknown
	}
	return ev
}

// codexTool fills a tool event: apply_patch reports the files its headers
// name; any other command is summarized; a non-zero exit code fails it.
func codexTool(ev *Event, p codexPayload, opt Options) {
	var in struct {
		Command json.RawMessage `json:"command"`
	}
	_ = json.Unmarshal(p.ToolInput, &in)
	cmd := commandString(in.Command)
	if p.ToolName == "apply_patch" {
		ev.Paths = PatchPaths(cmd, ev.Cwd, opt)
	} else if cmd != "" {
		ev.Summary = Command(cmd)
	}
	var resp struct {
		ExitCode *int `json:"exit_code"`
	}
	if json.Unmarshal(p.ToolResponse, &resp) == nil && resp.ExitCode != nil {
		ev.ExitCode = resp.ExitCode
		if *resp.ExitCode != 0 {
			ev.Status = StatusFailed
		}
	}
}

// commandString reads a command given as a string or an argv array.
func commandString(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var argv []string
	if json.Unmarshal(raw, &argv) == nil {
		return strings.Join(argv, " ")
	}
	return ""
}
