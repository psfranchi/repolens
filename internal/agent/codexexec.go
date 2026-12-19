package agent

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strconv"
	"time"
)

// execItem decodes only metadata and opt-in assistant text from an item.
type execItem struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Command  string `json:"command"`
	Text     string `json:"text"`
	Status   Status `json:"status"`
	ExitCode *int   `json:"exit_code"`
	Changes  []struct {
		Path string `json:"path"`
		Kind Op     `json:"kind"`
	} `json:"changes"`
}

type codexExecStream struct {
	cwd, session, turn, response string
	// invocation names this exec run inside its thread (from when its
	// thread started): turn keys are <thread>#<invocation>#<seq>, so a
	// resumed thread never reuses an earlier run's keys.
	invocation string
	opt        Options
	seq        int
	pending    map[string]Event
	done       map[string]bool
}

// NewCodexExecStream parses the JSON lines from one Codex exec invocation.
func NewCodexExecStream(cwd string, opt Options) StreamParser {
	return &codexExecStream{cwd: cwd, opt: opt}
}

func (s *codexExecStream) event(name string, recv time.Time) Event {
	return Event{Provider: Codex, SessionID: s.session, TurnKey: s.turn, Cwd: s.cwd,
		Name: name, RecvAt: recv, Kind: KindUnknown, Status: StatusUnknown}
}

func (s *codexExecStream) Line(line []byte, recv time.Time) []Event {
	return cleanEvents(s.line(line, recv))
}

func (s *codexExecStream) End(recv time.Time) []Event { return cleanEvents(s.end(recv)) }

func (s *codexExecStream) line(line []byte, recv time.Time) []Event {
	var p struct {
		Type     string   `json:"type"`
		ThreadID string   `json:"thread_id"`
		Item     execItem `json:"item"`
	}
	if json.Unmarshal(line, &p) != nil {
		return []Event{s.event("", recv)}
	}
	ev := s.event(Command(p.Type), recv)
	switch p.Type {
	case "thread.started":
		if p.ThreadID != "" && s.turn == "" {
			s.session, s.seq = p.ThreadID, 0
			s.invocation = strconv.FormatInt(recv.UnixNano(), 36)
			ev.SessionID, ev.Kind, ev.Status = s.session, KindSessionStart, ""
		}
	case "turn.started":
		if s.session != "" && s.turn == "" {
			s.seq++
			s.turn = s.session + "#" + s.invocation + "#" + strconv.Itoa(s.seq)
			s.pending = make(map[string]Event)
			s.done = make(map[string]bool)
			ev.TurnKey, ev.Kind, ev.Status = s.turn, KindPrompt, ""
		}
	case "item.started", "item.completed":
		if s.turn != "" && p.Item.ID != "" {
			return s.item(ev, p.Item)
		}
	case "turn.completed":
		if s.turn != "" {
			return []Event{s.finish(ev, KindStop, StatusCompleted)}
		}
	case "turn.failed":
		if s.turn != "" {
			return []Event{s.finish(ev, KindStopFailure, StatusFailed)}
		}
	case "error":
		return []Event{s.finish(ev, KindStopFailure, StatusFailed)}
	}
	return []Event{ev}
}

func (s *codexExecStream) item(ev Event, item execItem) []Event {
	if s.done[item.ID] {
		return nil
	}
	started, pending := s.pending[item.ID]
	if item.Type == "agent_message" {
		// Codex emits completed messages without a corresponding start.
		if ev.Name == "item.completed" {
			if s.opt.Text {
				s.response = Text(item.Text)
			}
			delete(s.pending, item.ID)
			s.done[item.ID] = true
		} else if !pending {
			s.pending[item.ID] = ev
		}
		return nil
	}
	tool := s.tool(ev, item)
	if tool.Kind == KindUnknown {
		if ev.Name == "item.completed" && !pending {
			s.done[item.ID] = true
		}
		return []Event{ev}
	}
	if ev.Name == "item.started" {
		s.pending[item.ID] = tool
		return nil
	}
	if !pending {
		s.done[item.ID] = true
		return []Event{ev}
	}
	if started.Tool != tool.Tool {
		return []Event{ev}
	}
	delete(s.pending, item.ID)
	s.done[item.ID] = true
	tool.Status = StatusCompleted
	if d := tool.RecvAt.Sub(started.RecvAt); d > 0 {
		tool.Duration = d.Milliseconds()
	}
	if item.Status == StatusFailed || (tool.ExitCode != nil && *tool.ExitCode != 0) {
		tool.Status = StatusFailed
	}
	return []Event{tool}
}

func (s *codexExecStream) tool(ev Event, item execItem) Event {
	switch item.Type {
	case "command_execution":
		ev.Tool, ev.Summary, ev.ExitCode = "Bash", Command(item.Command), item.ExitCode
		ev.Dirs, ev.NewWorktrees = ShellDirs(item.Command, s.cwd)
		ev.GitOp = GitOps(item.Command, s.cwd)
		ev.LocalLLM = LocalLLMCall(item.Command)
	case "file_change":
		ev.Tool = "apply_patch"
		for _, c := range item.Changes {
			if c.Path != "" && (c.Kind == OpAdd || c.Kind == OpUpdate || c.Kind == OpDelete) {
				path := c.Path
				if !filepath.IsAbs(path) {
					path = absPath(path, s.cwd)
				}
				ev.Paths = append(ev.Paths, change(path, "", c.Kind, s.opt))
			}
		}
	default:
		return ev
	}
	ev.Kind, ev.ToolUseID = KindTool, item.ID
	return ev
}

func (s *codexExecStream) finish(ev Event, kind Kind, status Status) Event {
	ev.Kind, ev.Status, ev.Response = kind, status, s.response
	s.turn, s.response, s.pending, s.done = "", "", nil, nil
	return ev
}

func (s *codexExecStream) end(recv time.Time) []Event {
	if s.turn == "" {
		return nil
	}
	ids := make([]string, 0, len(s.pending))
	for id := range s.pending {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	events := make([]Event, 0, len(ids)+1)
	for _, id := range ids {
		// Unfinished: it keeps the time it started and never counts as
		// a reported change.
		ev := s.pending[id]
		ev.Status = StatusInterrupted
		events = append(events, ev)
	}
	return append(events, s.finish(s.event("", recv), KindInterrupt, StatusInterrupted))
}
