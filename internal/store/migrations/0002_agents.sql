-- 0002_agents: agent sessions, turns and events (milestones 4–5).
-- Additive only: existing rows keep their meaning; v1 code paths that
-- never write these columns get the defaults.

ALTER TABLE repos ADD COLUMN agent_text INTEGER NOT NULL DEFAULT 0 CHECK (agent_text IN (0, 1));

ALTER TABLE sessions ADD COLUMN cwd TEXT NOT NULL DEFAULT '';
ALTER TABLE sessions ADD COLUMN agent_label TEXT NOT NULL DEFAULT '';
ALTER TABLE sessions ADD COLUMN last_event_at INTEGER;

-- kind: 'user' (a prompt the user typed) or 'continuation' (the agent
-- resumed on its own, e.g. after a background subagent). Text columns are
-- NULL unless the repository opted in to agent text. open_tasks: space-
-- separated ids of background work still running after the turn's Stop.
ALTER TABLE turns ADD COLUMN kind TEXT NOT NULL DEFAULT 'user' CHECK (kind IN ('user', 'continuation'));
ALTER TABLE turns ADD COLUMN prompt_text TEXT;
ALTER TABLE turns ADD COLUMN response_text TEXT;
ALTER TABLE turns ADD COLUMN open_tasks TEXT NOT NULL DEFAULT '';

-- One sanitized agent event. dedupe_key makes re-ingesting a spool batch
-- (or a hook registered twice) harmless.
CREATE TABLE agent_events (
	id          INTEGER PRIMARY KEY,
	dedupe_key  TEXT    NOT NULL UNIQUE,
	session_id  INTEGER NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
	turn_id     INTEGER REFERENCES turns(id) ON DELETE SET NULL,
	worktree_id INTEGER REFERENCES worktrees(id) ON DELETE SET NULL, -- from cwd
	client      TEXT    NOT NULL, -- claude, codex, codex-exec
	kind        TEXT    NOT NULL,
	name        TEXT    NOT NULL DEFAULT '',
	tool        TEXT    NOT NULL DEFAULT '',
	tool_use_id TEXT    NOT NULL DEFAULT '',
	agent_id    TEXT    NOT NULL DEFAULT '',
	agent_type  TEXT    NOT NULL DEFAULT '',
	status      TEXT    NOT NULL DEFAULT '',
	summary     TEXT    NOT NULL DEFAULT '',
	recv_at     INTEGER NOT NULL,
	duration_ms INTEGER NOT NULL DEFAULT 0,
	exit_code   INTEGER
) STRICT;

-- Files an event reported changing. path is relative to worktree_id's
-- checkout, or absolute when no monitored checkout contains it.
CREATE TABLE agent_event_paths (
	event_id    INTEGER NOT NULL REFERENCES agent_events(id) ON DELETE CASCADE,
	path        TEXT    NOT NULL,
	worktree_id INTEGER REFERENCES worktrees(id) ON DELETE SET NULL,
	op          TEXT    NOT NULL CHECK (op IN ('add', 'update', 'delete', 'rename')),
	orig_path   TEXT    NOT NULL DEFAULT '',
	excluded    INTEGER NOT NULL DEFAULT 0 CHECK (excluded IN (0, 1)),
	PRIMARY KEY (event_id, path)
) STRICT;

-- Observations that happened during an agent turn (any number of turns).
CREATE TABLE observation_turns (
	observation_id INTEGER NOT NULL REFERENCES observations(id) ON DELETE CASCADE,
	turn_id        INTEGER NOT NULL REFERENCES turns(id) ON DELETE CASCADE,
	PRIMARY KEY (observation_id, turn_id)
) STRICT;

-- Per ingest client: what arrived and what went wrong.
CREATE TABLE adapter_health (
	client        TEXT    PRIMARY KEY,
	last_event_at INTEGER,
	events        INTEGER NOT NULL DEFAULT 0,
	unknown       INTEGER NOT NULL DEFAULT 0,
	duplicates    INTEGER NOT NULL DEFAULT 0,
	drops         INTEGER NOT NULL DEFAULT 0,
	errors        INTEGER NOT NULL DEFAULT 0,
	last_error    TEXT    NOT NULL DEFAULT ''
) STRICT;

CREATE INDEX agent_events_session_recv ON agent_events(session_id, recv_at);
CREATE INDEX agent_events_turn ON agent_events(turn_id);
CREATE INDEX agent_events_worktree_recv ON agent_events(worktree_id, recv_at);
CREATE INDEX agent_event_paths_worktree_path ON agent_event_paths(worktree_id, path);
CREATE INDEX observation_turns_turn ON observation_turns(turn_id);
CREATE INDEX turns_session_key ON turns(session_id, provider_turn_key);
CREATE INDEX observations_turn ON observations(turn_id);
CREATE INDEX observations_session ON observations(session_id);
