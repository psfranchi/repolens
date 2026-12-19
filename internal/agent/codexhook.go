package agent

import (
	"encoding/json"
	"regexp"
	"strconv"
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
	Model        json.RawMessage `json:"model"` // a common field: the session's model; decoded leniently
}

// ParseCodexHook reads one Codex hook payload received at recv.
func ParseCodexHook(raw []byte, recv time.Time, opt Options) Event {
	return cleanEvent(parseCodexHook(raw, recv, opt))
}

func parseCodexHook(raw []byte, recv time.Time, opt Options) Event {
	ev := Event{Provider: Codex, Kind: KindUnknown, RecvAt: recv}
	var p codexPayload
	if err := json.Unmarshal(raw, &p); err != nil {
		ev.Status = StatusUnknown
		return ev
	}
	ev.SessionID, ev.Name, ev.TurnKey = p.SessionID, p.Event, p.TurnID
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
		Model   string          `json:"model"` // an Ollama MCP tool's model
	}
	_ = json.Unmarshal(p.ToolInput, &in)
	cmd := commandString(in.Command)
	if p.ToolName == "apply_patch" {
		ev.Paths = PatchPaths(cmd, ev.Cwd, opt)
	} else if cmd != "" {
		ev.Summary, ev.GitCommit = ShellSummary(cmd, ev.Cwd), gitCommit.MatchString(scanPrefix(cmd))
		ev.Dirs, ev.NewWorktrees = ShellDirs(cmd, ev.Cwd)
		ev.GitOp = GitOps(cmd, ev.Cwd)
		ev.LocalLLM = LocalLLMCall(cmd)
	}
	if l := LocalLLMTool(p.ToolName, in.Model); l.Provider != "" {
		ev.LocalLLM = l
	}
	if code, ok := codexExitCode(p.ToolResponse); ok {
		ev.ExitCode = &code
		if code != 0 {
			ev.Status = StatusFailed
		}
	}
}

// exitCodeLine starts Codex's tool_response text: "Exit code: N\n...".
var exitCodeLine = regexp.MustCompile(`^Exit code: (-?\d+)`)

// codexExitCode reads a tool's exit code from its response: a string
// starting "Exit code: N" (Codex 0.175), or an object with exit_code (the
// docs). Nothing else of the response is read.
func codexExitCode(raw json.RawMessage) (int, bool) {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		m := exitCodeLine.FindStringSubmatch(text)
		if m == nil {
			return 0, false
		}
		n, err := strconv.Atoi(m[1])
		return n, err == nil
	}
	var resp struct {
		ExitCode *int `json:"exit_code"`
	}
	if json.Unmarshal(raw, &resp) == nil && resp.ExitCode != nil {
		return *resp.ExitCode, true
	}
	return 0, false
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
