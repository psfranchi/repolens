package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"

	"github.com/psfranchi/repolens/internal/agent"
	"github.com/psfranchi/repolens/internal/model"
)

// turnStates maps stored turn states to the model's.
var turnStates = map[string]model.TurnState{
	turnOpen: model.TurnRunning, turnCompleted: model.TurnDone, turnFailed: model.TurnFailed,
	turnInterrupted: model.TurnInterrupted, turnUnknown: model.TurnUnknown,
}

// interactions reads agent turns (row ids) as model interactions: their
// tool calls and the files those reported, keyed by turn row id. Turns that
// no longer exist are skipped.
func (s *Store) interactions(ctx context.Context, ids []int64) (map[int64]model.Interaction, error) {
	out := map[int64]model.Interaction{}
	for _, id := range ids {
		if _, ok := out[id]; ok {
			continue
		}
		it, ok, err := s.interaction(ctx, id)
		if err != nil {
			return nil, err
		}
		if ok {
			out[id] = it
		}
	}
	return out, nil
}

func (s *Store) interaction(ctx context.Context, id int64) (model.Interaction, bool, error) {
	var it model.Interaction
	var provider, session, key, kind, state, openTasks string
	var start int64
	var end sql.NullInt64
	var prompt, response sql.NullString
	err := s.r.QueryRowContext(ctx, `
		SELECT s.provider, s.provider_session_id, coalesce(t.provider_turn_key, '#' || t.seq), t.seq, t.kind, t.state,
			t.started_at, t.ended_at, t.prompt_text, t.response_text, t.open_tasks, coalesce(t.model, s.model, '')
		FROM turns t JOIN sessions s ON s.id = t.session_id WHERE t.id = ?`, id).
		Scan(&provider, &session, &key, &it.Seq, &kind, &state, &start, &end, &prompt, &response, &openTasks, &it.Model)
	if errors.Is(err, sql.ErrNoRows) {
		return it, false, nil
	}
	if err != nil {
		return it, false, err
	}
	it.Provider = sourceOf(provider)
	it.ID = model.InteractionID(it.Provider, session, key)
	it.SessionID, it.Continuation, it.State = session, kind == "continuation", turnStates[state]
	it.Start, it.Prompt, it.Response = time.Unix(0, start), prompt.String, response.String
	if !agent.ValidModelName(it.Model) {
		it.Model = ""
	}
	if end.Valid {
		it.End = time.Unix(0, end.Int64)
	}
	if state == turnCompleted && openTasks != "" {
		// Stopped, but subagents it launched in the background still run.
		it.State, it.End = model.TurnRunning, time.Time{}
	}

	rows, err := s.r.QueryContext(ctx, `
		SELECT e.id, e.kind, e.tool, e.summary, e.status, e.recv_at, e.exit_code, e.agent_id, e.agent_type,
			e.git_verb, e.git_class, coalesce(e.local_provider, ''), coalesce(e.local_model, '')
		FROM agent_events e WHERE e.turn_id = ? ORDER BY e.recv_at, e.id`, id)
	if err != nil {
		return it, false, err
	}
	var toolIDs []int64
	for rows.Next() {
		var eid, at int64
		var ekind, agentID, agentType string
		var exit sql.NullInt64
		var gitVerb, gitClass sql.NullString
		var tc model.ToolCall
		if err := rows.Scan(&eid, &ekind, &tc.Tool, &tc.Summary, &tc.Status, &at, &exit, &agentID, &agentType,
			&gitVerb, &gitClass, &tc.LocalLLM.Provider, &tc.LocalLLM.Model); err != nil {
			rows.Close()
			return it, false, err
		}
		if agentID == "" && agentType != "" && it.Agent == "" {
			it.Agent = agentType
		}
		if agentID != "" && agentType != "" && !slices.Contains(it.Subagents, agentType) {
			it.Subagents = append(it.Subagents, agentType)
		}
		if agentID != "" {
			addRun(&it, agentID, agentType, ekind, time.Unix(0, at))
		}
		if ekind != "tool" {
			continue
		}
		tc.At = time.Unix(0, at)
		if agentID != "" {
			tc.Agent, tc.AgentID = agentType, agentID
		}
		if exit.Valid {
			n := int(exit.Int64)
			tc.ExitCode = &n
		}
		tc.GitOp = toolGitOp(tc.Summary, gitVerb, gitClass)
		if !agent.ValidLocalLLM(tc.LocalLLM) {
			tc.LocalLLM = model.LocalLLM{}
		}
		it.Tools = append(it.Tools, tc)
		toolIDs = append(toolIDs, eid)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return it, false, err
	}
	for i, eid := range toolIDs {
		paths, err := s.eventPaths(ctx, eid)
		if err != nil {
			return it, false, err
		}
		it.Tools[i].Paths = paths
		if it.Tools[i].Status != string(agent.StatusCompleted) {
			continue // a failed or unfinished call reported no change
		}
		for _, p := range paths {
			if !slices.ContainsFunc(it.Reported, func(r model.ReportedFile) bool { return r.Worktree == p.Worktree && r.Path == p.Path }) {
				it.Reported = append(it.Reported, p)
			}
		}
	}
	return it, true, nil
}

// addRun records an event of subagent id in the turn's runs.
func addRun(it *model.Interaction, id, typ, kind string, at time.Time) {
	i := slices.IndexFunc(it.Runs, func(r model.SubagentRun) bool { return r.ID == id })
	if i < 0 {
		it.Runs = append(it.Runs, model.SubagentRun{ID: id, Type: typ, Start: at, End: at})
		i = len(it.Runs) - 1
	}
	r := &it.Runs[i]
	if r.Type == "" {
		r.Type = typ
	}
	if at.Before(r.Start) {
		r.Start = at
	}
	if at.After(r.End) {
		r.End = at
	}
	r.Stopped = r.Stopped || kind == string(agent.KindSubagentStop)
}

func (s *Store) eventPaths(ctx context.Context, eventID int64) ([]model.ReportedFile, error) {
	rows, err := s.r.QueryContext(ctx, `
		SELECT p.path, coalesce(w.key, ''), p.op, p.orig_path, p.excluded
		FROM agent_event_paths p LEFT JOIN worktrees w ON w.id = p.worktree_id WHERE p.event_id = ? ORDER BY p.rowid`, eventID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.ReportedFile
	for rows.Next() {
		var f model.ReportedFile
		var excluded int
		if err := rows.Scan(&f.Path, &f.Worktree, &f.Op, &f.From, &excluded); err != nil {
			return nil, err
		}
		f.Excluded = excluded == 1
		out = append(out, f)
	}
	return out, rows.Err()
}

// agentActivity is the timeline entry of a turn in one worktree: its
// `agent` observation, listing the files the turn reported there.
func agentActivity(key, wtKey string, source model.Source, start, end int64, it model.Interaction) model.Activity {
	a := model.Activity{ID: key, Worktree: wtKey, Type: model.ActivityAgent, Source: source,
		Start: time.Unix(0, start), End: time.Unix(0, end), Attribution: model.AttributionReported, Turns: []string{it.ID}}
	for _, f := range it.Reported {
		if f.Worktree == wtKey {
			a.Files = append(a.Files, f.Path)
		}
	}
	return a
}

// AgentTurns reads the named turns as live events: one per `agent`
// observation of the turn in a live checkout (the first also carries the
// interaction), or a bare interaction event when the turn touched no
// checkout. A ref without a turn key names its session's latest turn.
func (s *Store) AgentTurns(ctx context.Context, refs []TurnRef) ([]model.Event, error) {
	var ids []int64
	for _, r := range refs {
		var id int64
		q := `SELECT t.id FROM turns t JOIN sessions s ON s.id = t.session_id
			WHERE s.provider = ? AND s.provider_session_id = ? AND t.provider_turn_key = ?`
		args := []any{r.Provider, r.SessionID, r.TurnKey}
		if r.TurnKey == "" {
			q = `SELECT t.id FROM turns t JOIN sessions s ON s.id = t.session_id
				WHERE s.provider = ? AND s.provider_session_id = ? ORDER BY t.seq DESC LIMIT 1`
			args = args[:2]
		}
		err := s.r.QueryRowContext(ctx, q, args...).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	its, err := s.interactions(ctx, ids)
	if err != nil {
		return nil, err
	}
	var out []model.Event
	for _, id := range ids {
		it, ok := its[id]
		if !ok {
			continue
		}
		rows, err := s.r.QueryContext(ctx, `
			SELECT o.key, w.key, o.source, o.start, o."end" FROM observations o JOIN worktrees w ON w.id = o.worktree_id
			WHERE o.kind = 'agent' AND o.turn_id = ? AND w.removed_at IS NULL ORDER BY o.id`, id)
		if err != nil {
			return nil, err
		}
		first := len(out)
		for rows.Next() {
			var key, wtKey, source string
			var start, end int64
			if err := rows.Scan(&key, &wtKey, &source, &start, &end); err != nil {
				rows.Close()
				return nil, err
			}
			out = append(out, model.Event{Activity: agentActivity(key, wtKey, sourceOf(source), start, end, it)})
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
		if len(out) == first {
			out = append(out, model.Event{})
		}
		out[first].Interaction = &it
	}
	return out, nil
}

// AgentHealth lists the adapter health as the UI shows it.
func (s *Store) AgentHealth(ctx context.Context) (model.AgentHealth, error) {
	hs, err := s.AdapterHealth(ctx)
	if err != nil {
		return nil, err
	}
	out := make(model.AgentHealth, len(hs))
	for i, h := range hs {
		out[i] = model.AdapterHealth{Client: h.Client, LastEvent: h.LastEvent, Events: h.Events, Unknown: h.Unknown,
			Drops: h.Drops, Errors: h.Errors}
	}
	return out, nil
}

// linkTurns links the worktree's loaded observations (by row id) to the
// agent turns they happened during, oldest turn first, and returns those
// turns. An agent observation lists the files its turn reported in the
// worktree.
func (s *Store) linkTurns(ctx context.Context, w loadWT, cutoff int64, obs map[int64]*model.Activity) ([]model.Interaction, error) {
	rows, err := s.r.QueryContext(ctx, `
		SELECT ot.observation_id, ot.turn_id FROM observation_turns ot
		JOIN observations o ON o.id = ot.observation_id JOIN turns t ON t.id = ot.turn_id
		WHERE o.worktree_id = ? AND o."end" >= ? ORDER BY t.started_at, t.id`, w.id, cutoff)
	if err != nil {
		return nil, err
	}
	type link struct{ obs, turn int64 }
	var links []link
	var ids []int64
	for rows.Next() {
		var l link
		if err := rows.Scan(&l.obs, &l.turn); err != nil {
			rows.Close()
			return nil, err
		}
		if _, ok := obs[l.obs]; !ok {
			continue // beyond the activity cap
		}
		links = append(links, l)
		if !slices.Contains(ids, l.turn) {
			ids = append(ids, l.turn)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	its, err := s.interactions(ctx, ids)
	if err != nil {
		return nil, err
	}
	for _, l := range links {
		it, ok := its[l.turn]
		if !ok {
			continue
		}
		a := obs[l.obs]
		a.Turns = append(a.Turns, it.ID)
		if a.Type == model.ActivityAgent && len(a.Files) == 0 {
			a.Files = agentActivity(a.ID, w.key, a.Source, 0, 0, it).Files
		}
	}
	out := make([]model.Interaction, 0, len(ids))
	for _, id := range ids {
		if it, ok := its[id]; ok {
			out = append(out, it)
		}
	}
	return out, nil
}

// toolGitOp is a tool call's stored git operation. An event recorded
// before git operations were (NULL) gets its summary classified: a
// command summary names the operation, a description names none.
func toolGitOp(summary string, verb, class sql.NullString) model.GitOp {
	if !verb.Valid || !class.Valid {
		return agent.GitOps(summary, "") // no directory: by the words' shape
	}
	op := model.GitOp{Verb: verb.String, Class: model.GitClass(class.String)}
	if !agent.ValidGitOp(op) {
		return model.GitOp{}
	}
	return op
}
