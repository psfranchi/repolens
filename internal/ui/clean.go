package ui

import "github.com/psfranchi/repolens/internal/model"

// Agent data is stripped of control characters when it is parsed; the UI
// strips it again as it enters the screen state, since stored rows (and
// rows written by an older build) are only as clean as what wrote them.
// File names are the exception: they keep their identity (`a\nb.go` is
// not `ab.go`) and are escaped where they are shown (displayPath).

func printable(s string) string { return model.StripControls(s, false) }

// cleanInteraction is it with every string printable (prompt and response
// keep newlines and tabs). Slices are copied: the caller's stay as they are.
func cleanInteraction(it model.Interaction) model.Interaction {
	it.SessionID, it.Agent = printable(it.SessionID), printable(it.Agent)
	it.Prompt, it.Response = model.StripControls(it.Prompt, true), model.StripControls(it.Response, true)
	it.Subagents = cleanEach(it.Subagents, printable)
	it.Tools = cleanEach(it.Tools, func(tc model.ToolCall) model.ToolCall {
		tc.Tool, tc.Summary, tc.Agent, tc.AgentID = printable(tc.Tool), printable(tc.Summary), printable(tc.Agent), printable(tc.AgentID)
		return tc
	})
	it.Runs = cleanEach(it.Runs, func(r model.SubagentRun) model.SubagentRun {
		r.ID, r.Type = printable(r.ID), printable(r.Type)
		return r
	})
	return it
}

// cleanEach is a copy of xs with clean applied to each (nil stays nil).
func cleanEach[T any](xs []T, clean func(T) T) []T {
	if xs == nil {
		return nil
	}
	out := make([]T, len(xs))
	for i, x := range xs {
		out[i] = clean(x)
	}
	return out
}

// cleanEvent makes an event's interaction printable before it enters the
// state.
func cleanEvent(e model.Event) model.Event {
	if e.Interaction != nil {
		it := cleanInteraction(*e.Interaction)
		e.Interaction = &it
	}
	return e
}

// cleanState makes a restored state's interactions printable.
func cleanState(st *model.State) {
	for id, it := range st.Interactions {
		st.Interactions[id] = cleanInteraction(it)
	}
}
