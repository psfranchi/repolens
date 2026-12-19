package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/psfranchi/repolens/internal/agent"
)

// Session and turn states as stored.
const (
	sessionActive = "active"
	sessionEnded  = "ended"

	turnOpen        = "open"
	turnCompleted   = "completed"
	turnFailed      = "failed"
	turnInterrupted = "interrupted"
	turnUnknown     = "unknown" // closed without its Stop: session end, next prompt, idle
)

// IngestResult counts what IngestEvents did with a batch.
type IngestResult struct {
	Inserted   int // new agent_events rows
	Duplicates int // already recorded (same dedupe key)
	Unknown    int // unreadable or unattachable: counted in health only
	// Rejected: records the schema refused (forged values); rolled back
	// alone, counted in health as unknown.
	Rejected int
}

// IngestEvents records a batch of spooled agent events in one
// transaction: sessions, turns, events, their reported paths, one `agent`
// observation per turn per worktree, and adapter health. Events are
// attached to the monitored checkout containing their cwd (or path).
// Re-ingesting a batch changes nothing.
func (s *Store) IngestEvents(ctx context.Context, recs []agent.Record) (IngestResult, error) {
	var res IngestResult
	err := s.do(ctx, func(tx *sql.Tx) error {
		res = IngestResult{}
		wts, err := liveWorktrees(ctx, tx)
		if err != nil {
			return err
		}
		for _, r := range recs {
			outcome, err := ingestSavepoint(ctx, tx, wts, r)
			if err != nil {
				return err
			}
			switch outcome {
			case ingested:
				res.Inserted++
			case duplicate:
				res.Duplicates++
			case unknown:
				res.Unknown++
			case rejected:
				res.Rejected++
			}
			if err := bumpHealth(ctx, tx, r, outcome); err != nil {
				return err
			}
		}
		return nil
	})
	return res, err
}

// sessionEndRepeat: a SessionEnd this soon after the session's last one
// repeats it.
const sessionEndRepeat = 5 * time.Second

type outcome int

const (
	ingested outcome = iota
	duplicate
	unknown
	rejected
)

// ingestSavepoint runs ingestOne in its own savepoint: a record the
// schema refuses (a constraint, only reachable with a forged spool line)
// is rolled back alone instead of failing the batch, which would block
// every later drain. Other errors still fail the batch, to be retried.
func ingestSavepoint(ctx context.Context, tx *sql.Tx, wts worktreeSet, r agent.Record) (outcome, error) {
	if _, err := tx.ExecContext(ctx, `SAVEPOINT ingest_record`); err != nil {
		return 0, err
	}
	o, err := ingestOne(ctx, tx, wts, r)
	if err != nil {
		if !isConstraint(err) {
			return 0, err
		}
		if _, err := tx.ExecContext(ctx, `ROLLBACK TO ingest_record`); err != nil {
			return 0, err
		}
		o = rejected
	}
	_, err = tx.ExecContext(ctx, `RELEASE ingest_record`)
	return o, err
}

// isConstraint: SQLite refused a value (SQLITE_CONSTRAINT and its
// extended codes).
func isConstraint(err error) bool {
	var coded interface{ Code() int }
	return errors.As(err, &coded) && coded.Code()&0xff == 19
}

// worktreeRef is a live checkout, for mapping agent paths onto it.
type worktreeRef struct {
	id   int64
	key  string
	path string
}

type worktreeSet []worktreeRef

func liveWorktrees(ctx context.Context, tx *sql.Tx) (worktreeSet, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id, key, path FROM worktrees WHERE removed_at IS NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out worktreeSet
	for rows.Next() {
		var w worktreeRef
		if err := rows.Scan(&w.id, &w.key, &w.path); err != nil {
			return nil, err
		}
		w.path = filepath.Clean(w.path)
		out = append(out, w)
	}
	return out, rows.Err()
}

// containing returns the deepest checkout containing p, with p relative
// to it ("." for the checkout itself).
func (ws worktreeSet) containing(p string) (worktreeRef, string, bool) {
	if p == "" {
		return worktreeRef{}, "", false
	}
	p = filepath.Clean(p)
	var best worktreeRef
	found := false
	for _, w := range ws {
		rel, err := filepath.Rel(w.path, p)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		if !found || len(w.path) > len(best.path) {
			best, found = w, true
		}
	}
	if !found {
		return best, "", false
	}
	rel, _ := filepath.Rel(best.path, p)
	return best, filepath.ToSlash(rel), true
}

// dedupeKey identifies an event across re-ingestion: tool calls by their
// tool_use_id, prompts by their turn key, everything else by its receive
// time as well.
func dedupeKey(r agent.Record) string {
	e := r.Event
	parts := []string{string(e.Provider), e.SessionID, string(e.Kind), e.Name, e.AgentID}
	switch {
	case e.Kind == agent.KindTool && e.ToolUseID != "":
		parts = append(parts, e.ToolUseID)
	case e.Kind == agent.KindPrompt && e.TurnKey != "":
		parts = append(parts, e.TurnKey)
	default:
		parts = append(parts, e.TurnKey, e.ToolUseID, strconv.FormatInt(r.RecvNS, 10))
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:16])
}

func ingestOne(ctx context.Context, tx *sql.Tx, wts worktreeSet, r agent.Record) (outcome, error) {
	e := r.Event
	if e.Kind == agent.KindUnknown || e.SessionID == "" || e.Provider == "" {
		return unknown, nil
	}
	key := dedupeKey(r)
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM agent_events WHERE dedupe_key = ?`, key).Scan(&n); err != nil {
		return 0, err
	}
	if n > 0 {
		return duplicate, nil
	}
	if e.Kind == agent.KindSessionEnd {
		// Codex can end a session twice in a row, or end one that sent
		// nothing else: neither adds a session or an event. (A resumed
		// session ending again later still counts.)
		var ends sql.NullInt64
		err := tx.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM agent_events
				WHERE session_id = s.id AND kind = ? AND recv_at >= ?)
			FROM sessions s WHERE s.provider = ? AND s.provider_session_id = ?`,
			string(agent.KindSessionEnd), r.RecvNS-int64(sessionEndRepeat), string(e.Provider), e.SessionID).Scan(&ends)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && ends.Int64 > 0) {
			return duplicate, nil
		}
		if err != nil {
			return 0, err
		}
	}
	at := r.RecvNS
	cwdWT, _, cwdOK := wts.containing(e.Cwd)
	sessionID, err := upsertSession(ctx, tx, e, at, cwdWT, cwdOK)
	if err != nil {
		return 0, err
	}
	turnID, err := applyTurn(ctx, tx, sessionID, e, at)
	if err != nil {
		return 0, err
	}
	if e.Kind == agent.KindSessionEnd {
		if _, err := tx.ExecContext(ctx, `UPDATE turns SET state = ?, ended_at = ? WHERE session_id = ? AND state = ?`,
			turnUnknown, at, sessionID, turnOpen); err != nil {
			return 0, err
		}
		// Background subagents end with their session.
		if _, err := tx.ExecContext(ctx, `UPDATE turns SET open_tasks = '' WHERE session_id = ? AND open_tasks != ''`,
			sessionID); err != nil {
			return 0, err
		}
	}
	var wtID sql.NullInt64
	if cwdOK {
		wtID = sql.NullInt64{Int64: cwdWT.id, Valid: true}
	}
	var exit sql.NullInt64
	if e.ExitCode != nil {
		exit = sql.NullInt64{Int64: int64(*e.ExitCode), Valid: true}
	}
	var eventID int64
	if err := tx.QueryRowContext(ctx, `
		INSERT INTO agent_events(dedupe_key, session_id, turn_id, worktree_id, client, kind, name, tool, tool_use_id,
			agent_id, agent_type, status, summary, recv_at, duration_ms, exit_code, git_verb, git_class,
			local_provider, local_model)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`,
		key, sessionID, nullID(turnID), wtID, r.Client, string(e.Kind), e.Name, e.Tool, e.ToolUseID,
		e.AgentID, e.AgentType, string(e.Status), e.Summary, at, e.Duration, exit,
		e.GitOp.Verb, string(e.GitOp.Class), nullText(e.LocalLLM.Provider), nullText(e.LocalLLM.Model)).Scan(&eventID); err != nil {
		return 0, err
	}
	touched := map[int64]bool{}
	if cwdOK && turnID != 0 {
		touched[cwdWT.id] = true
	}
	for _, p := range e.Paths {
		w, rel, ok := wts.containing(p.Path)
		path, from := p.Path, p.From
		var pw sql.NullInt64
		if ok {
			path, pw = rel, sql.NullInt64{Int64: w.id, Valid: true}
			if from != "" {
				if fw, frel, fok := wts.containing(from); fok && fw.id == w.id {
					from = frel
				}
			}
			if turnID != 0 {
				touched[w.id] = true
			}
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO agent_event_paths(event_id, path, worktree_id, op, orig_path, excluded) VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT(event_id, path) DO UPDATE SET op = excluded.op, orig_path = excluded.orig_path`,
			eventID, path, pw, string(p.Op), from, boolInt(p.Excluded)); err != nil {
			return 0, err
		}
	}
	for wid := range touched {
		if err := upsertTurnObservation(ctx, tx, wid, sessionID, turnID, e.Provider, at); err != nil {
			return 0, err
		}
	}
	return ingested, nil
}

func nullID(id int64) sql.NullInt64 { return sql.NullInt64{Int64: id, Valid: id != 0} }

// nullText stores "" as NULL.
func nullText(s string) sql.NullString { return sql.NullString{String: s, Valid: s != ""} }

// mainModel is the model an event names for its session and turn: only
// the main agent's (a subagent may run on another).
func mainModel(e agent.Event) sql.NullString {
	if e.AgentID != "" {
		return sql.NullString{}
	}
	return nullText(e.Model)
}

// upsertSession records the session and returns its row id.
func upsertSession(ctx context.Context, tx *sql.Tx, e agent.Event, at int64, w worktreeRef, wOK bool) (int64, error) {
	var wid sql.NullInt64
	if wOK {
		wid = sql.NullInt64{Int64: w.id, Valid: true}
	}
	var id int64
	err := tx.QueryRowContext(ctx, `
		INSERT INTO sessions(provider, provider_session_id, worktree_id, started_at, state, cwd, last_event_at, model)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(provider, provider_session_id) DO UPDATE SET
			worktree_id = coalesce(worktree_id, excluded.worktree_id),
			started_at = min(started_at, excluded.started_at),
			cwd = CASE WHEN cwd = '' THEN excluded.cwd ELSE cwd END,
			last_event_at = max(coalesce(last_event_at, 0), excluded.last_event_at),
			model = coalesce(excluded.model, model)
		RETURNING id`,
		string(e.Provider), e.SessionID, wid, at, sessionActive, e.Cwd, at, mainModel(e)).Scan(&id)
	if err != nil {
		return 0, err
	}
	if e.Kind == agent.KindSessionEnd {
		_, err = tx.ExecContext(ctx, `UPDATE sessions SET state = ?, ended_at = max(coalesce(ended_at, 0), ?) WHERE id = ?`,
			sessionEnded, at, id)
	}
	return id, err
}

// applyTurn finds (or opens) the event's turn and applies what the event
// says about it; 0 when the event belongs to no turn.
func applyTurn(ctx context.Context, tx *sql.Tx, sessionID int64, e agent.Event, at int64) (int64, error) {
	if e.TurnKey == "" {
		return 0, nil
	}
	var id int64
	var openTasks string
	err := tx.QueryRowContext(ctx, `SELECT id, open_tasks FROM turns WHERE session_id = ? AND provider_turn_key = ?`,
		sessionID, e.TurnKey).Scan(&id, &openTasks)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		kind := "user"
		if e.Continuation {
			kind = "continuation"
		}
		// A new turn starts on the session's current model (a Stop
		// naming another replaces it).
		err = tx.QueryRowContext(ctx, `
			INSERT INTO turns(session_id, seq, provider_turn_key, started_at, state, kind, model)
			VALUES (?, (SELECT coalesce(max(seq), 0) + 1 FROM turns WHERE session_id = ?), ?, ?, ?, ?,
				(SELECT model FROM sessions WHERE id = ?)) RETURNING id`,
			sessionID, sessionID, e.TurnKey, at, turnOpen, kind, sessionID).Scan(&id)
		if err != nil {
			return 0, err
		}
	case err != nil:
		return 0, err
	default:
		if _, err := tx.ExecContext(ctx, `UPDATE turns SET started_at = min(started_at, ?) WHERE id = ?`, at, id); err != nil {
			return 0, err
		}
	}
	set := func(q string, args ...any) error {
		_, err := tx.ExecContext(ctx, `UPDATE turns SET `+q+` WHERE id = ?`, append(args, id)...)
		return err
	}
	if m := mainModel(e); m.Valid {
		// The latest the turn's events name (a /model switch mid-turn).
		if err := set(`model = ?`, m); err != nil {
			return 0, err
		}
	}
	switch e.Kind {
	case agent.KindPrompt:
		if e.Continuation {
			err = set(`kind = 'continuation'`)
		} else if e.Prompt != "" {
			err = set(`prompt_text = ?`, e.Prompt)
		}
	case agent.KindStop, agent.KindStopFailure, agent.KindInterrupt:
		state := map[agent.Kind]string{agent.KindStop: turnCompleted, agent.KindStopFailure: turnFailed, agent.KindInterrupt: turnInterrupted}[e.Kind]
		var tasks []string
		tasks, err = stillRunning(ctx, tx, id, e.Background)
		if err == nil {
			err = set(`state = ?, ended_at = max(coalesce(ended_at, 0), ?), open_tasks = ?`, state, at, strings.Join(tasks, " "))
		}
		if err == nil && e.Response != "" {
			err = set(`response_text = ?`, e.Response)
		}
	case agent.KindSubagentStop:
		if e.AgentID != "" && openTasks != "" {
			tasks := slices.DeleteFunc(strings.Fields(openTasks), func(t string) bool { return t == e.AgentID })
			err = set(`open_tasks = ?`, strings.Join(tasks, " "))
			if err == nil && len(tasks) == 0 && openTasks != "" {
				err = set(`ended_at = max(coalesce(ended_at, 0), ?)`, at) // its last background work ended
			}
		}
	}
	return id, err
}

// stillRunning drops from a Stop's background tasks those whose
// SubagentStop the turn already recorded (it can arrive first).
func stillRunning(ctx context.Context, tx *sql.Tx, turnID int64, background []string) ([]string, error) {
	if len(background) == 0 {
		return nil, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT agent_id FROM agent_events WHERE turn_id = ? AND kind = ? AND agent_id != ''`,
		turnID, string(agent.KindSubagentStop))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	done := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		done[id] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return slices.DeleteFunc(slices.Clone(background), func(t string) bool { return done[t] }), nil
}

// turnObservationKey is the `agent` observation of a turn in a worktree.
// The suffix is not a number, so resume's activity counter skips it.
func turnObservationKey(wtKey string, turnID int64) string {
	return fmt.Sprintf("%s#agent-%d", wtKey, turnID)
}

// upsertTurnObservation records (or extends) the turn's `agent`
// observation in a worktree: reported by the agent, spanning its events.
func upsertTurnObservation(ctx context.Context, tx *sql.Tx, wid, sessionID, turnID int64, p agent.Provider, at int64) error {
	var wtKey string
	if err := tx.QueryRowContext(ctx, `SELECT key FROM worktrees WHERE id = ?`, wid).Scan(&wtKey); err != nil {
		return err
	}
	var start int64
	if err := tx.QueryRowContext(ctx, `SELECT started_at FROM turns WHERE id = ?`, turnID).Scan(&start); err != nil {
		return err
	}
	var oid int64
	err := tx.QueryRowContext(ctx, `
		INSERT INTO observations(key, worktree_id, kind, source, observed_at, start, "end", summary, session_id, turn_id, attribution)
		VALUES (?, ?, 'agent', ?, ?, ?, ?, '', ?, ?, 'reported')
		ON CONFLICT(key) DO UPDATE SET start = min(start, excluded.start), "end" = max("end", excluded."end"),
			observed_at = max(observed_at, excluded.observed_at)
		RETURNING id`,
		turnObservationKey(wtKey, turnID), wid, string(p), at, min(start, at), at, sessionID, turnID).Scan(&oid)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT OR IGNORE INTO observation_turns(observation_id, turn_id) VALUES (?, ?)`, oid, turnID)
	return err
}

func bumpHealth(ctx context.Context, tx *sql.Tx, r agent.Record, o outcome) error {
	client := r.Client
	if client == "" {
		client = "unknown"
	}
	_, err := tx.ExecContext(ctx, `
		INSERT INTO adapter_health(client, last_event_at, events, unknown, duplicates) VALUES (?, ?, 1, ?, ?)
		ON CONFLICT(client) DO UPDATE SET last_event_at = max(coalesce(last_event_at, 0), excluded.last_event_at),
			events = events + 1, unknown = unknown + excluded.unknown, duplicates = duplicates + excluded.duplicates`,
		client, r.RecvNS, boolInt(o == unknown || o == rejected), boolInt(o == duplicate))
	return err
}

// Attribution says how sure RepoLens is that an agent made a change.
type Attribution string

const (
	Observed           Attribution = "observed"             // seen in git/fs only
	ObservedDuringTurn Attribution = "observed_during_turn" // happened while an agent turn was open
	Reported           Attribution = "reported"             // the agent reported changing the file
)

var attributionRank = map[Attribution]int{Observed: 0, ObservedDuringTurn: 1, Reported: 2}

// AttributionUpdate upgrades one observation.
type AttributionUpdate struct {
	Observation string // observation key (model activity ID)
	Attribution Attribution
	// Source is the provider ("claude", "codex") or "unknown" when the
	// overlapping turns disagree.
	Source string
	// Turns are the agent turns (provider, session, turn key) the change
	// happened during; the first one becomes the observation's turn.
	Turns []TurnRef
}

// TurnRef names a turn by its provider identity.
type TurnRef struct {
	Provider  string
	SessionID string // provider session id
	TurnKey   string
}

// TurnEnd is a turn closed without its Stop (agent.TurnClose).
type TurnEnd struct {
	Ref TurnRef
	At  time.Time
}

// CloseTurns ends the named turns that are still open, state unknown (a
// turn that stopped meanwhile keeps its state), and stops waiting for
// their background work.
func (s *Store) CloseTurns(ctx context.Context, ends []TurnEnd) error {
	if len(ends) == 0 {
		return nil
	}
	return s.do(ctx, func(tx *sql.Tx) error {
		for _, e := range ends {
			if _, err := tx.ExecContext(ctx, `UPDATE turns SET state = ?, ended_at = max(coalesce(ended_at, 0), ?)
				WHERE state = ? AND provider_turn_key = ? AND session_id =
					(SELECT id FROM sessions WHERE provider = ? AND provider_session_id = ?)`,
				turnUnknown, e.At.UnixNano(), turnOpen, e.Ref.TurnKey, e.Ref.Provider, e.Ref.SessionID); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE turns SET open_tasks = '', ended_at = max(coalesce(ended_at, 0), ?)
				WHERE open_tasks != '' AND provider_turn_key = ? AND session_id =
					(SELECT id FROM sessions WHERE provider = ? AND provider_session_id = ?)`,
				e.At.UnixNano(), e.Ref.TurnKey, e.Ref.Provider, e.Ref.SessionID); err != nil {
				return err
			}
		}
		return nil
	})
}

// Attribute upgrades observations' attribution: never downwards
// (observed → observed during a turn → reported), and links them to the
// turns they overlapped. Unknown observations or turns are skipped.
func (s *Store) Attribute(ctx context.Context, ups []AttributionUpdate) error {
	return s.do(ctx, func(tx *sql.Tx) error {
		for _, u := range ups {
			rank, ok := attributionRank[u.Attribution]
			if !ok {
				return fmt.Errorf("store: unknown attribution %q", u.Attribution)
			}
			var oid int64
			var cur string
			err := tx.QueryRowContext(ctx, `SELECT id, attribution FROM observations WHERE key = ?`, u.Observation).Scan(&oid, &cur)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return err
			}
			var first struct{ session, turn sql.NullInt64 }
			for _, t := range u.Turns {
				var sid, tid int64
				err := tx.QueryRowContext(ctx, `SELECT s.id, t.id FROM turns t JOIN sessions s ON s.id = t.session_id
					WHERE s.provider = ? AND s.provider_session_id = ? AND t.provider_turn_key = ?`,
					t.Provider, t.SessionID, t.TurnKey).Scan(&sid, &tid)
				if errors.Is(err, sql.ErrNoRows) {
					continue
				}
				if err != nil {
					return err
				}
				if !first.turn.Valid {
					first.session, first.turn = sql.NullInt64{Int64: sid, Valid: true}, sql.NullInt64{Int64: tid, Valid: true}
				}
				if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO observation_turns(observation_id, turn_id) VALUES (?, ?)`, oid, tid); err != nil {
					return err
				}
			}
			if rank <= attributionRank[Attribution(cur)] {
				continue
			}
			source := u.Source
			if !validSource[source] {
				source = "unknown"
			}
			if _, err := tx.ExecContext(ctx, `UPDATE observations SET attribution = ?, source = ?,
				session_id = coalesce(?, session_id), turn_id = coalesce(?, turn_id) WHERE id = ?`,
				string(u.Attribution), source, first.session, first.turn, oid); err != nil {
				return err
			}
		}
		return nil
	})
}

var validSource = map[string]bool{"git": true, "fs": true, "codex": true, "claude": true, "unknown": true}

// RecordIngestProblem notes an ingest-side problem in adapter health:
// spool drops (cumulative count) or a drain error.
func (s *Store) RecordIngestProblem(ctx context.Context, client string, drops int64, errMsg string) error {
	return s.do(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO adapter_health(client, drops, errors, last_error) VALUES (?, ?, ?, ?)
			ON CONFLICT(client) DO UPDATE SET drops = max(drops, excluded.drops), errors = errors + excluded.errors,
				last_error = CASE WHEN excluded.last_error = '' THEN last_error ELSE excluded.last_error END`,
			client, drops, boolInt(errMsg != ""), errMsg)
		return err
	})
}

// AdapterHealth is one ingest client's counters.
type AdapterHealth struct {
	Client                                     string
	LastEvent                                  time.Time // zero: never
	Events, Unknown, Duplicates, Drops, Errors int64
	LastError                                  string
}

// AdapterHealth lists every client's counters, by name.
func (s *Store) AdapterHealth(ctx context.Context) ([]AdapterHealth, error) {
	rows, err := s.r.QueryContext(ctx, `SELECT client, last_event_at, events, unknown, duplicates, drops, errors, last_error
		FROM adapter_health ORDER BY client`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AdapterHealth
	for rows.Next() {
		var h AdapterHealth
		var last sql.NullInt64
		if err := rows.Scan(&h.Client, &last, &h.Events, &h.Unknown, &h.Duplicates, &h.Drops, &h.Errors, &h.LastError); err != nil {
			return nil, err
		}
		if last.Valid {
			h.LastEvent = time.Unix(0, last.Int64)
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// SetAgentText turns stored prompt/response text on or off for a
// repository. Turning it off does not delete text already stored (purge
// does).
func (s *Store) SetAgentText(ctx context.Context, repoID int64, on bool) error {
	return s.do(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE repos SET agent_text = ? WHERE id = ?`, boolInt(on), repoID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return fmt.Errorf("store: no repo %d", repoID)
		}
		return nil
	})
}

// agentScope filters agent rows to repository ?1 (0: every repository):
// events in its checkouts or of sessions started in them.
const (
	repoWorktrees     = `(SELECT id FROM worktrees WHERE repo_id = ?1)`
	agentEventInScope = `(?1 = 0 OR worktree_id IN ` + repoWorktrees + ` OR session_id IN (SELECT id FROM sessions WHERE worktree_id IN ` + repoWorktrees + `))`
	sessionInScope    = `(?1 = 0 OR worktree_id IN ` + repoWorktrees + `)`
)

// AgentPurge counts deleted agent rows.
type AgentPurge struct{ Sessions, Turns, Events int64 }

// purgeAgentsBefore deletes agent events received before ?2, then the
// turns (with their stored text) and sessions left without events that
// ended before it, in repository repoID (0: all).
func purgeAgentsBefore(ctx context.Context, tx *sql.Tx, repoID, before int64) (AgentPurge, error) {
	var p AgentPurge
	var err error
	if p.Events, err = exec(ctx, tx, `DELETE FROM agent_events WHERE recv_at < ?2 AND `+agentEventInScope, repoID, before); err != nil {
		return p, err
	}
	if p.Turns, err = exec(ctx, tx, `DELETE FROM turns WHERE coalesce(ended_at, started_at) < ?2
		AND NOT EXISTS (SELECT 1 FROM agent_events e WHERE e.turn_id = turns.id)
		AND (?1 = 0 OR session_id IN (SELECT id FROM sessions WHERE `+sessionInScope+`))`, repoID, before); err != nil {
		return p, err
	}
	p.Sessions, err = exec(ctx, tx, `DELETE FROM sessions WHERE coalesce(last_event_at, started_at) < ?2
		AND NOT EXISTS (SELECT 1 FROM turns t WHERE t.session_id = sessions.id)
		AND NOT EXISTS (SELECT 1 FROM agent_events e WHERE e.session_id = sessions.id)
		AND `+sessionInScope, repoID, before)
	return p, err
}

// purgeAgentsAll deletes every agent session (with its turns, text and
// events) in repository repoID, and other sessions' reported paths in its
// checkouts. Run it before the worktrees are deleted.
func purgeAgentsAll(ctx context.Context, tx *sql.Tx, repoID int64) (AgentPurge, error) {
	var p AgentPurge
	if repoID == 0 {
		for _, c := range []struct {
			n *int64
			q string
		}{{&p.Sessions, `SELECT count(*) FROM sessions`}, {&p.Turns, `SELECT count(*) FROM turns`}, {&p.Events, `SELECT count(*) FROM agent_events`}} {
			if err := tx.QueryRowContext(ctx, c.q).Scan(c.n); err != nil {
				return p, err
			}
		}
		for _, q := range []string{`DELETE FROM sessions`, `DELETE FROM adapter_health`} {
			if _, err := tx.ExecContext(ctx, q); err != nil {
				return p, err
			}
		}
		return p, nil
	}
	var err error
	if p.Events, err = exec(ctx, tx, `DELETE FROM agent_events WHERE `+agentEventInScope, repoID); err != nil {
		return p, err
	}
	if _, err = exec(ctx, tx, `DELETE FROM agent_event_paths WHERE worktree_id IN `+repoWorktrees, repoID); err != nil {
		return p, err
	}
	if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM turns WHERE session_id IN (SELECT id FROM sessions WHERE `+sessionInScope+`)`, repoID).Scan(&p.Turns); err != nil {
		return p, err
	}
	p.Sessions, err = exec(ctx, tx, `DELETE FROM sessions WHERE `+sessionInScope, repoID)
	return p, err
}
