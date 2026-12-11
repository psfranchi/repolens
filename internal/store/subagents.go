package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"

	"github.com/psfranchi/repolens/internal/agent"
)

// Claude background subagents. Their events are filed (by
// agent.Tracker.Normalize) under the turn that launched them; the store
// keeps what a restarted tracker needs to go on doing so, and repairs
// turns recorded before that: a launching turn waiting for subagents that
// stopped under another turn, or a turn opened by a subagent's stray
// prompt_id that never gets a Stop.

// AgentSessions returns the state of the active Claude sessions a new
// agent.Tracker needs (agent.Tracker.Restore): each session's latest user
// turn and the turn that launched each of its subagents.
func (s *Store) AgentSessions(ctx context.Context) ([]agent.SessionState, error) {
	rows, err := s.r.QueryContext(ctx, `SELECT id, provider_session_id FROM sessions
		WHERE provider = ? AND state = ? ORDER BY id`, string(agent.Claude), sessionActive)
	if err != nil {
		return nil, err
	}
	type sess struct {
		id  int64
		key string
	}
	var ss []sess
	for rows.Next() {
		var x sess
		if err := rows.Scan(&x.id, &x.key); err != nil {
			rows.Close()
			return nil, err
		}
		ss = append(ss, x)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var out []agent.SessionState
	for _, x := range ss {
		st := agent.SessionState{Provider: agent.Claude, SessionID: x.key}
		// The latest turn a prompt opened, else the latest turn.
		err := s.r.QueryRowContext(ctx, `SELECT provider_turn_key FROM turns t WHERE session_id = ? AND provider_turn_key IS NOT NULL
			ORDER BY EXISTS (SELECT 1 FROM agent_events e WHERE e.turn_id = t.id AND e.kind = ?) DESC, seq DESC LIMIT 1`,
			x.id, string(agent.KindPrompt)).Scan(&st.Current)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if st.Runs, err = s.agentRuns(ctx, x.id); err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, nil
}

// agentRuns finds each subagent's launching turn: the turn of its latest
// SubagentStart (a resumed subagent starts again), else of its first
// event. It stopped when a SubagentStop followed that start.
func (s *Store) agentRuns(ctx context.Context, sessionID int64) ([]agent.AgentRun, error) {
	rows, err := s.r.QueryContext(ctx, `
		SELECT e.agent_id, e.kind, e.recv_at, t.provider_turn_key FROM agent_events e JOIN turns t ON t.id = e.turn_id
		WHERE e.session_id = ? AND e.agent_id != '' AND t.provider_turn_key IS NOT NULL ORDER BY e.recv_at, e.id`, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []agent.AgentRun
	index := map[string]int{}
	for rows.Next() {
		var id, kind, turn string
		var at int64
		if err := rows.Scan(&id, &kind, &at, &turn); err != nil {
			return nil, err
		}
		i, ok := index[id]
		if !ok {
			i = len(out)
			index[id] = i
			out = append(out, agent.AgentRun{ID: id, TurnKey: turn})
		}
		switch agent.Kind(kind) {
		case agent.KindSubagentStart:
			out[i].TurnKey, out[i].Stopped = turn, false
		case agent.KindSubagentStop:
			out[i].Stopped = true
		}
	}
	return out, rows.Err()
}

// ReconcileTurns repairs Claude turns left running by subagent events
// filed under the wrong turn, and returns them:
//   - a stopped turn waiting for background tasks drops each task that
//     sent a SubagentStop after the turn started (under any turn of the
//     session), each another turn launched (its latest SubagentStart by
//     the turn's Stop is in another turn: Claude lists every running
//     task), and each that never sent a subagent event (not a subagent);
//   - an open turn holding only subagent events (a stray prompt_id: no
//     prompt, no Stop) closes, done at its last event, once each of those
//     subagents sent a SubagentStop after its events there.
//
// Turns without such evidence are left as they are.
func (s *Store) ReconcileTurns(ctx context.Context) ([]TurnRef, error) {
	var out []TurnRef
	err := s.do(ctx, func(tx *sql.Tx) error {
		out = nil
		rows, err := tx.QueryContext(ctx, `
			SELECT t.id, t.session_id, s.provider_session_id, t.provider_turn_key, t.state, t.open_tasks, t.started_at,
				coalesce(t.ended_at, t.started_at)
			FROM turns t JOIN sessions s ON s.id = t.session_id
			WHERE s.provider = ? AND t.provider_turn_key IS NOT NULL
				AND ((t.state = ? AND t.open_tasks != '') OR t.state = ?)
			ORDER BY t.session_id, t.seq`, string(agent.Claude), turnCompleted, turnOpen)
		if err != nil {
			return err
		}
		type turn struct {
			id, session, start int64
			end                int64
			sessionKey, key    string
			state, tasks       string
		}
		var ts []turn
		for rows.Next() {
			var t turn
			if err := rows.Scan(&t.id, &t.session, &t.sessionKey, &t.key, &t.state, &t.tasks, &t.start, &t.end); err != nil {
				rows.Close()
				return err
			}
			ts = append(ts, t)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, t := range ts {
			var changed bool
			if t.state == turnCompleted {
				changed, err = settleOpenTasks(ctx, tx, t.id, t.session, t.start, t.end, t.tasks)
			} else {
				changed, err = closeStrayTurn(ctx, tx, t.id, t.session)
			}
			if err != nil {
				return err
			}
			if changed {
				out = append(out, TurnRef{Provider: string(agent.Claude), SessionID: t.sessionKey, TurnKey: t.key})
			}
		}
		return nil
	})
	return out, err
}

// settleOpenTasks drops a stopped turn's background tasks that are over,
// belong to another turn or were never subagents.
func settleOpenTasks(ctx context.Context, tx *sql.Tx, turnID, sessionID, start, end int64, openTasks string) (bool, error) {
	tasks := strings.Fields(openTasks)
	var keep []string
	for _, id := range tasks {
		var events, stopsAfter int64
		var launcher sql.NullInt64
		err := tx.QueryRowContext(ctx, `SELECT count(*), coalesce(sum(kind = ? AND recv_at >= ?), 0),
				(SELECT turn_id FROM agent_events WHERE session_id = ? AND agent_id = ? AND kind = ? AND recv_at <= ?
					ORDER BY recv_at DESC, id DESC LIMIT 1)
			FROM agent_events WHERE session_id = ? AND agent_id = ?`,
			string(agent.KindSubagentStop), start, sessionID, id, string(agent.KindSubagentStart), end, sessionID, id).
			Scan(&events, &stopsAfter, &launcher)
		if err != nil {
			return false, err
		}
		other := launcher.Valid && launcher.Int64 != turnID
		if events > 0 && stopsAfter == 0 && !other {
			keep = append(keep, id)
		}
	}
	if slices.Equal(keep, tasks) {
		return false, nil
	}
	_, err := tx.ExecContext(ctx, `UPDATE turns SET open_tasks = ? WHERE id = ?`, strings.Join(keep, " "), turnID)
	return err == nil, err
}

// closeStrayTurn closes an open turn holding only subagent events once
// every one of those subagents stopped.
func closeStrayTurn(ctx context.Context, tx *sql.Tx, turnID, sessionID int64) (bool, error) {
	var main, total, last int64
	if err := tx.QueryRowContext(ctx, `SELECT coalesce(sum(agent_id = ''), 0), count(*), coalesce(max(recv_at), 0)
		FROM agent_events WHERE turn_id = ?`, turnID).Scan(&main, &total, &last); err != nil {
		return false, err
	}
	if main > 0 || total == 0 {
		return false, nil // the main agent worked in it: a real turn
	}
	var running int64
	err := tx.QueryRowContext(ctx, `
		SELECT count(*) FROM (SELECT agent_id, max(recv_at) AS seen FROM agent_events WHERE turn_id = ? GROUP BY agent_id) a
		WHERE NOT EXISTS (SELECT 1 FROM agent_events e WHERE e.session_id = ? AND e.agent_id = a.agent_id
			AND e.kind = ? AND e.recv_at >= a.seen)`,
		turnID, sessionID, string(agent.KindSubagentStop)).Scan(&running)
	if err != nil || running > 0 {
		return false, err
	}
	_, err = tx.ExecContext(ctx, `UPDATE turns SET state = ?, ended_at = ? WHERE id = ?`, turnCompleted, last, turnID)
	return err == nil, err
}
