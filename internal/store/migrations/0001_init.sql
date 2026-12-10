-- 0001_init: the M3 history schema.
-- Timestamps are UTC unix nanoseconds (INTEGER). Rows have INTEGER primary
-- keys; `key` columns hold the model ID the UI uses.

CREATE TABLE meta (
	k TEXT PRIMARY KEY,
	v ANY
) STRICT;

CREATE TABLE repos (
	id         INTEGER PRIMARY KEY,
	common_dir TEXT    NOT NULL UNIQUE,
	name       TEXT    NOT NULL,
	toplevel   TEXT    NOT NULL,
	registered INTEGER NOT NULL DEFAULT 0 CHECK (registered IN (0, 1)),
	added_at   INTEGER NOT NULL,
	removed_at INTEGER
) STRICT;

-- gen is persisted: a new generation only when a removed path reappears.
CREATE TABLE worktrees (
	id         INTEGER PRIMARY KEY,
	repo_id    INTEGER NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
	path       TEXT    NOT NULL,
	gen        INTEGER NOT NULL CHECK (gen >= 1),
	key        TEXT    NOT NULL UNIQUE,
	first_seen INTEGER NOT NULL,
	last_seen  INTEGER NOT NULL,
	removed_at INTEGER,
	UNIQUE (repo_id, path, gen)
) STRICT;

CREATE TABLE tracker_state (
	worktree_id INTEGER PRIMARY KEY REFERENCES worktrees(id) ON DELETE CASCADE,
	head_oid    TEXT    NOT NULL DEFAULT '',
	branch      TEXT    NOT NULL DEFAULT '',
	detached    INTEGER NOT NULL DEFAULT 0 CHECK (detached IN (0, 1)),
	unborn      INTEGER NOT NULL DEFAULT 0 CHECK (unborn IN (0, 1)),
	updated_at  INTEGER NOT NULL
) STRICT;

CREATE TABLE runs (
	id           INTEGER PRIMARY KEY,
	pid          INTEGER NOT NULL,
	version      TEXT    NOT NULL,
	started_at   INTEGER NOT NULL,
	heartbeat_at INTEGER NOT NULL,
	ended_at     INTEGER,
	clean_exit   INTEGER NOT NULL DEFAULT 0 CHECK (clean_exit IN (0, 1))
) STRICT;

CREATE TABLE coverage (
	worktree_id INTEGER NOT NULL REFERENCES worktrees(id) ON DELETE CASCADE,
	run_id      INTEGER NOT NULL REFERENCES runs(id) ON DELETE CASCADE,
	start       INTEGER NOT NULL,
	last_seen   INTEGER NOT NULL,
	PRIMARY KEY (worktree_id, run_id)
) STRICT;

CREATE TABLE blobs (
	hash        TEXT    PRIMARY KEY, -- sha256 hex of the raw bytes
	size        INTEGER NOT NULL,    -- raw bytes
	stored_size INTEGER NOT NULL,    -- bytes in data
	codec       TEXT    NOT NULL CHECK (codec IN ('raw', 'deflate')),
	data        BLOB    NOT NULL,
	created_at  INTEGER NOT NULL
) STRICT;

CREATE TABLE git_blobs (
	repo_id INTEGER NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
	oid     TEXT    NOT NULL,
	hash    TEXT    NOT NULL REFERENCES blobs(hash),
	PRIMARY KEY (repo_id, oid)
) STRICT;

CREATE TABLE sessions (
	id                  INTEGER PRIMARY KEY,
	provider            TEXT    NOT NULL,
	provider_session_id TEXT    NOT NULL,
	worktree_id         INTEGER REFERENCES worktrees(id) ON DELETE SET NULL,
	started_at          INTEGER NOT NULL,
	ended_at            INTEGER,
	state               TEXT    NOT NULL,
	UNIQUE (provider, provider_session_id)
) STRICT;

CREATE TABLE turns (
	id                INTEGER PRIMARY KEY,
	session_id        INTEGER NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
	seq               INTEGER NOT NULL,
	provider_turn_key TEXT,
	started_at        INTEGER NOT NULL,
	ended_at          INTEGER,
	state             TEXT    NOT NULL,
	UNIQUE (session_id, seq)
) STRICT;

CREATE TABLE observations (
	id           INTEGER PRIMARY KEY,
	key          TEXT    NOT NULL UNIQUE,
	worktree_id  INTEGER NOT NULL REFERENCES worktrees(id) ON DELETE CASCADE,
	kind         TEXT    NOT NULL CHECK (kind IN ('save', 'stage', 'commit', 'head', 'startup', 'gap', 'resume', 'agent')),
	source       TEXT    NOT NULL CHECK (source IN ('git', 'fs', 'codex', 'claude', 'unknown')),
	observed_at  INTEGER NOT NULL,
	provider_at  INTEGER,
	start        INTEGER NOT NULL,
	"end"        INTEGER NOT NULL,
	summary      TEXT    NOT NULL DEFAULT '',
	head_kind    TEXT,
	commit_oid   TEXT,
	run_id       INTEGER REFERENCES runs(id) ON DELETE SET NULL,
	session_id   INTEGER REFERENCES sessions(id) ON DELETE SET NULL,
	turn_id      INTEGER REFERENCES turns(id) ON DELETE SET NULL,
	attribution  TEXT    NOT NULL DEFAULT 'observed' CHECK (attribution IN ('observed', 'reported', 'observed_during_turn'))
) STRICT;

CREATE TABLE file_versions (
	id          INTEGER PRIMARY KEY,
	key         TEXT    NOT NULL UNIQUE,
	worktree_id INTEGER NOT NULL REFERENCES worktrees(id) ON DELETE CASCADE,
	path        TEXT    NOT NULL,
	orig_path   TEXT    NOT NULL DEFAULT '',
	seq         INTEGER NOT NULL,
	prior_id    INTEGER REFERENCES file_versions(id) ON DELETE SET NULL,
	observed_at INTEGER NOT NULL,
	state       TEXT    NOT NULL,
	commit_oid  TEXT    NOT NULL DEFAULT '',
	x           TEXT    NOT NULL DEFAULT '',
	y           TEXT    NOT NULL DEFAULT '',
	at_startup  INTEGER NOT NULL DEFAULT 0 CHECK (at_startup IN (0, 1)),
	resumed     INTEGER NOT NULL DEFAULT 0 CHECK (resumed IN (0, 1)),
	from_label  TEXT    NOT NULL DEFAULT '',
	to_label    TEXT    NOT NULL DEFAULT '',
	head_oid    TEXT    NOT NULL DEFAULT '',
	index_oid   TEXT    NOT NULL DEFAULT '',
	work_hash   TEXT    REFERENCES blobs(hash),
	index_hash  TEXT    REFERENCES blobs(hash),
	snapshot    TEXT    NOT NULL DEFAULT 'none' CHECK (snapshot IN ('stored', 'excluded', 'binary', 'too_large', 'evicted', 'absent', 'none')),
	size        INTEGER NOT NULL DEFAULT 0,
	UNIQUE (worktree_id, path, seq)
) STRICT;

CREATE TABLE observation_versions (
	observation_id INTEGER NOT NULL REFERENCES observations(id) ON DELETE CASCADE,
	version_id     INTEGER NOT NULL REFERENCES file_versions(id) ON DELETE CASCADE,
	PRIMARY KEY (observation_id, version_id)
) STRICT;

CREATE TABLE tracker_paths (
	worktree_id       INTEGER NOT NULL REFERENCES worktrees(id) ON DELETE CASCADE,
	path              TEXT    NOT NULL,
	x                 TEXT    NOT NULL DEFAULT '',
	y                 TEXT    NOT NULL DEFAULT '',
	orig_path         TEXT    NOT NULL DEFAULT '',
	untracked         INTEGER NOT NULL DEFAULT 0 CHECK (untracked IN (0, 1)),
	conflict          INTEGER NOT NULL DEFAULT 0 CHECK (conflict IN (0, 1)),
	index_oid         TEXT    NOT NULL DEFAULT '',
	stat              TEXT    NOT NULL DEFAULT '',
	content_hash      TEXT,
	seq               INTEGER NOT NULL DEFAULT 0,
	latest_version_id INTEGER REFERENCES file_versions(id) ON DELETE SET NULL,
	PRIMARY KEY (worktree_id, path)
) STRICT;

CREATE TABLE path_seq (
	worktree_id INTEGER NOT NULL REFERENCES worktrees(id) ON DELETE CASCADE,
	path        TEXT    NOT NULL,
	seq         INTEGER NOT NULL,
	PRIMARY KEY (worktree_id, path)
) STRICT;

CREATE TABLE commits (
	repo_id     INTEGER NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
	oid         TEXT    NOT NULL,
	subject     TEXT    NOT NULL DEFAULT '',
	author      TEXT    NOT NULL DEFAULT '',
	author_time INTEGER NOT NULL DEFAULT 0,
	parents     TEXT    NOT NULL DEFAULT '', -- space-separated full SHAs
	PRIMARY KEY (repo_id, oid)
) STRICT;

CREATE TABLE commit_files (
	repo_id INTEGER NOT NULL,
	oid     TEXT    NOT NULL,
	path    TEXT    NOT NULL,
	PRIMARY KEY (repo_id, oid, path),
	FOREIGN KEY (repo_id, oid) REFERENCES commits(repo_id, oid) ON DELETE CASCADE
) STRICT;

CREATE TABLE worktree_commits (
	worktree_id    INTEGER NOT NULL REFERENCES worktrees(id) ON DELETE CASCADE,
	oid            TEXT    NOT NULL,
	observation_id INTEGER REFERENCES observations(id) ON DELETE SET NULL,
	backfilled     INTEGER NOT NULL DEFAULT 0 CHECK (backfilled IN (0, 1)),
	seen           INTEGER NOT NULL DEFAULT 0 CHECK (seen IN (0, 1)),
	rewritten      INTEGER NOT NULL DEFAULT 0 CHECK (rewritten IN (0, 1)),
	PRIMARY KEY (worktree_id, oid)
) STRICT;

CREATE TABLE review_pointers (
	worktree_id INTEGER NOT NULL REFERENCES worktrees(id) ON DELETE CASCADE,
	path        TEXT    NOT NULL,
	version_id  INTEGER NOT NULL REFERENCES file_versions(id),
	reviewed_at INTEGER NOT NULL,
	PRIMARY KEY (worktree_id, path)
) STRICT;

-- file_versions(worktree_id, path, seq) is covered by its UNIQUE constraint.
CREATE INDEX observations_worktree_end ON observations(worktree_id, "end");
CREATE INDEX file_versions_work_hash ON file_versions(work_hash);
CREATE INDEX file_versions_index_hash ON file_versions(index_hash);
CREATE INDEX worktree_commits_worktree_seen ON worktree_commits(worktree_id, seen);
