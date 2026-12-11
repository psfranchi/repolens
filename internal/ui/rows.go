package ui

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/psfranchi/repolens/internal/model"
)

// Timeline rows are the worktree's filtered activities shaped for reading:
// a continuation turn without tools has no row (its turn's screen says the
// result came back), consecutive saves of one file in one turn share a row,
// and each turn's subagents get rows under it.

// saveBurst is the longest pause between two saves of one file that still
// share a row.
const saveBurst = time.Minute

// subSep joins a turn row's ID and a subagent ID into the subagent row's ID.
const subSep = "\x00sub\x00"

// subagentRowID is the ID of the row of subagent agentID under turn row id.
func subagentRowID(id, agentID string) string { return id + subSep + agentID }

// subagentOf splits a subagent row's ID into its turn row and subagent.
func subagentOf(id string) (parent, agentID string, ok bool) {
	return strings.Cut(id, subSep)
}

// shapeRows applies the row rules to a newest-first activity list and
// records which activities each merged row stands for.
func (m *Model) shapeRows(list []model.Activity) []model.Activity {
	m.members = map[string][]string{}
	var out []model.Activity
	for _, a := range list {
		if m.emptyContinuation(a) {
			continue
		}
		if n := len(out); n > 0 && sameSaveRun(a, out[n-1]) {
			out[n-1] = m.mergeSave(out[n-1], a)
			continue
		}
		out = append(out, a)
	}
	var rows []model.Activity
	for _, a := range out {
		rows = append(rows, a)
		rows = append(rows, m.subagentRows(a)...)
	}
	return rows
}

// emptyContinuation reports a turn row whose turn the agent resumed on its
// own (a background subagent's result) and that ran no tool.
func (m *Model) emptyContinuation(a model.Activity) bool {
	its := m.st.ActivityInteractions(a)
	return a.Type == model.ActivityAgent && len(its) == 1 && its[0].Continuation && len(its[0].Tools) == 0
}

// sameSaveRun reports whether older continues newer's run of saves: one
// file, same worktree, source, attribution and turns, within saveBurst.
func sameSaveRun(older, newer model.Activity) bool {
	return older.Type == model.ActivitySave && newer.Type == model.ActivitySave &&
		len(older.Files) == 1 && len(newer.Files) == 1 && older.Files[0] == newer.Files[0] &&
		older.Worktree == newer.Worktree && older.Source == newer.Source && older.Attribution == newer.Attribution &&
		slices.Equal(sortedTurns(older), sortedTurns(newer)) && newer.Start.Sub(older.End) <= saveBurst
}

func sortedTurns(a model.Activity) []string {
	t := slices.Clone(a.Turns)
	slices.Sort(t)
	return t
}

// mergeSave folds the older save into row: the row takes the oldest
// member's ID (stable while newer saves join), versions oldest first.
func (m *Model) mergeSave(row, older model.Activity) model.Activity {
	members := m.members[row.ID]
	if members == nil {
		members = []string{row.ID}
	}
	delete(m.members, row.ID)
	row.ID = older.ID
	m.members[row.ID] = append(members, older.ID)
	row.Start = older.Start
	row.Saves = append(slices.Clone(older.Saves), row.Saves...)
	row.VersionIDs = append(slices.Clone(older.VersionIDs), row.VersionIDs...)
	return row
}

// rowMembers lists the activities a row stands for (itself when unmerged).
func (m *Model) rowMembers(id string) []string {
	if ms, ok := m.members[id]; ok {
		return ms
	}
	return []string{id}
}

// rowOf maps an activity ID to the row showing it.
func (m *Model) rowOf(id string) string {
	for row, ms := range m.members {
		if slices.Contains(ms, id) {
			return row
		}
	}
	return id
}

// subagentRows are a turn row's subagents, newest first, under it.
func (m *Model) subagentRows(a model.Activity) []model.Activity {
	its := m.st.ActivityInteractions(a)
	if a.Type != model.ActivityAgent || len(its) == 0 {
		return nil
	}
	runs := shownRuns(its[0])
	slices.SortStableFunc(runs, func(x, y model.SubagentRun) int { return y.End.Compare(x.End) })
	var out []model.Activity
	for _, r := range runs {
		out = append(out, model.Activity{ID: subagentRowID(a.ID, r.ID), Worktree: a.Worktree, Type: model.ActivityAgent,
			Source: a.Source, Start: r.Start, End: r.End, Attribution: a.Attribution, Turns: a.Turns})
	}
	return out
}

// shownRuns are the subagent runs that get timeline rows: those that ran
// tools or still run. A run that only stopped in this turn (its work was
// in an earlier one) is listed in the interaction screen only.
func shownRuns(it model.Interaction) []model.SubagentRun {
	var out []model.SubagentRun
	for _, r := range it.Runs {
		if !r.Stopped || len(runTools(it, r.ID)) > 0 {
			out = append(out, r)
		}
	}
	return out
}

// runState is a subagent's state: done once it stopped, else its turn's.
func runState(it model.Interaction, r model.SubagentRun) model.TurnState {
	if r.Stopped {
		return model.TurnDone
	}
	return it.State
}

// runTools are the tool calls a subagent ran (agentID ""; the main agent).
func runTools(it model.Interaction, agentID string) []model.ToolCall {
	var out []model.ToolCall
	for _, tc := range it.Tools {
		if tc.AgentID == agentID {
			out = append(out, tc)
		}
	}
	return out
}

// runName is "reviewer (a7f3c21…)".
func runName(r model.SubagentRun) string {
	typ := r.Type
	if typ == "" {
		typ = "subagent"
	}
	return typ + " (" + ansi.Truncate(r.ID, 8, "…") + ")"
}

// subagentSummary describes a subagent row within room cells:
// "claude · turn 7 · builder (a8401…) · 13 tools · running", narrower
// "↳ builder · 13 tools · running"; the state always stays.
func subagentSummary(it model.Interaction, r model.SubagentRun, room int) string {
	n := len(runTools(it, r.ID))
	tools := fmt.Sprintf("%d %s", n, plural(n, "tool"))
	typ := r.Type
	if typ == "" {
		typ = "subagent"
	}
	// Too narrow for the turn's title: the row reads as nested under it.
	st := runState(it, r)
	return withState(fitParts([][]string{
		{turnTitle(it), runName(r), tools},
		{turnTitle(it), typ, tools},
		{"↳ " + runName(r), tools},
		{"↳ " + typ, tools},
		{"↳ " + typ},
	}, string(st), room), st)
}

// fitParts joins the first candidate that fits room with " · " and the
// state, which is always kept: when none fits, the last candidate's first
// part is cut.
func fitParts(cands [][]string, state string, room int) string {
	for _, c := range cands {
		if s := strings.Join(append(slices.Clone(c), state), " · "); ansi.StringWidth(s) <= room {
			return s
		}
	}
	last := cands[len(cands)-1]
	rest := strings.Join(append(slices.Clone(last[1:]), state), " · ")
	head := room - ansi.StringWidth(rest) - len(" · ")
	if head < 2 {
		return ansi.Truncate(state, room, "…")
	}
	return ansi.Truncate(last[0], head, "…") + " · " + rest
}
