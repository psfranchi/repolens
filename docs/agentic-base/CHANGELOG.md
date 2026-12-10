# Changelog

All notable changes to this agentic template are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project uses [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [0.7.0] - 2026-12-10

### Added

- Optional engine advisor for `--kind auto`: set `dispatch.advisor` in `.agents/config.json` to an argv list (e.g. `["ai-quota", "advise", "--json"]`). It runs with `--current <claude|codex>` appended, argv only (no shell), 3 s timeout, env reduced to `PATH` / `HOME` / `LANG` / `LC_ALL` / `XDG_*`, stdin closed, and must print one JSON line `{"prefer": "claude"|"codex"|null, "switch": bool, "reason": str}` (reason reduced to a conservative charset, 200 chars max, printed as advisory data). Unset, missing, slow, non-zero or malformed → no advice. Helper: `.agents/hooks/_advisor.py` (stdlib). The config is read from the template's own repo, never the cwd; `argv[0]` must be a bare name or an absolute / `~/` path. It is code execution: review it like a hook.
- herdr-crew `spawn --kind auto` and `--from claude|codex`: the advisor's `prefer` when it says `switch`, else the caller's engine (`--from`, Codex env markers, `CLAUDECODE`, default claude); prints `kind auto → <kind> (…)`. Automatic switching is for read-only roles only: a write role stays on the caller's engine and prints the suggestion for the user to confirm with `--kind <engine>`. Agent arguments after `--` are dropped (with a warning) when auto switches engines. `up` has no `auto`.
- `scripts/agent-run <role> [--kind claude|codex|auto] --task … [--from …] [--dry-run]`: one role agent headless, `codex exec -s read-only|workspace-write -` (role brief + task, sandbox by the role's `readonly`) or `claude -p --agent <role>` (`--permission-mode acceptEdits` for write roles), prompt on stdin, run in the repo root with `AGENTIC_ROLE`, engine env markers removed. `--kind` defaults to the caller's engine; tasks starting with `-` are refused. Installed with the other runtime scripts.
- Human-only commit authorship is now enforced, not just instructed. `block-dangerous-git` denies, on every client, agent commits whose message carries an AI trailer (`Co-authored-by:`, `Generated with Claude Code`) and identity overrides: `git config` writes to `user` / `author` / `committer` name or email, `git -c user.*=`, `commit --author`, `GIT_AUTHOR_*` / `GIT_COMMITTER_*`. Reads such as `git config user.name` stay allowed. Known gap: `git commit -F file` with a file written by an earlier command.
- The sync defaults `"attribution": false` in `.claude/settings.json` (Claude Code adds no co-author to commits / PRs); an app's own `attribution` value is kept. `AGENTS.md` Git section and `docs/workflow.md` updated.

## [0.6.3] - 2026-11-28

### Added

- herdr crew trigger phrases **"in crew"** and **"use crew"** (e.g. "explore X in crew", "use crew to build it", "2 builders in crew"), equivalent to "in herdr" / "visible" / "in a pane". Updated the `herdr-crew` skill description, the `AGENTS.md` Dispatch row, `docs/herdr.md` and `docs/workflow.md`. Crew stays opt-in.

## [0.6.2] - 2026-11-28

### Added

- `SessionStart` resume hook (`.agents/hooks/resume-plan.py`, Claude Code + Codex): adds the newest open plan record (a `todo` / `doing` row in its `## Status` table) to the session context — file, title, open phases, count of other open plans. Silent when none is open; fails open. Cursor is not wired (relies on the contract rule).
- Doctor checks the global `herdr` skill for Claude (`~/.claude/skills/herdr/SKILL.md`) and Codex (`~/.agents/skills/herdr/SKILL.md`) against `herdr --skill`: `current` / `outdated` / `missing` / `unknown`, in the env block, console (with fix command) and `--json` (`herdr_skills`).

## [0.6.1] - 2026-11-28

### Added

- Plan records: on user OK the orchestrator saves the plan to `.agentic/plans/<yyyy-mm-dd>-<slug>.md` (gitignored) with a phase Status table, updated at each STOP; new sessions resume from it. Documented in `AGENTS.md`, `docs/workflow.md` and the generated Claude notes.

## [0.6.0] - 2026-11-27

Claude Code becomes the primary client; Cursor and Codex CLI are rendered from the same source.

### Added

- `.agents/` as the single source of truth: role agents (`agents/<role>.md` with `model_claude` / `model_cursor` / `model_codex`), skills, hooks and the communication rule. Role bodies are tool-neutral and carry a **role identity** clause (`claude --agent`, Codex custom agent, Cursor subagent, `AGENTIC_ROLE`, `ROLE: <role>`).
- `scripts/agentic_sync.py` (stdlib): renders `CLAUDE.md`, `.claude/` (agents, skills, `hooks` key of `settings.json`), `.cursor/` (agents, skills, rules, `hooks.json`) and `.codex/` (agent TOML, `hooks.json`). Manifest-owned (`.agents/.sync-manifest.json`), idempotent, prunes stale owned files, never touches user extras, `--check` exits 1 on drift, `--target` / `--clients`.
- Multi-client hooks: `_hooklib.py` with per-client I/O adapters; every hook takes `--client claude|cursor|codex`. Codex limits documented: no `ask` (degrades to deny with a "needs user confirmation" reason), one-time hook trust in the TUI.
- Generated `CLAUDE.md`: `@AGENTS.md`, `@overlays/<stack>/AGENTS.stack.md` for a real overlay, and Claude notes. An existing user-owned `CLAUDE.md` is never overwritten (warning if it lacks `@AGENTS.md`).
- Generated `.cursor/rules/00-contract.mdc` (always-apply pointer to `AGENTS.md` + orchestrator self-check).
- `AGENTS.md` sections: Role identity, Tool mapping (Claude Code / Cursor / Codex), Dispatch (built-in subagents by default; herdr crew on ask; `codex exec -s read-only`), Preferred CLI tools with an `agentic:env` marker block, Worktrees (worktrunk or `git worktree`), Git hook enforcement per client, Editing the template.
- Docs: `docs/clients.md` (layout, sync, per-client quirks, worktrees), `docs/herdr.md` (crew tab model, `scripts/herdr-crew` commands).
- Tests (`python3 -m unittest discover -s tests`): hook contracts per client, sync render / check / idempotency / ownership / `CLAUDE.md` handling.
- `.agentic/` gitignored (agent run reports).
- `scripts/herdr-crew` (stdlib; logic in `scripts/herdr_crew.py`): `spawn` / `ask` / `read` / `list` / `close` / `up` for role agents in one `crew` herdr tab. Claude (`--agent <role>`) by default, `--kind codex` with the sandbox from the role's `readonly` flag plus a `ROLE:` brief. `--task` / `ask --report` use a report-file contract (`.agentic/runs/<name>-<timestamp>.md`); read-only Codex replies between `BEGIN REPORT` / `END REPORT` and the report is captured from the pane. Never answers blocked agents (exit 3); `close` only touches crew-tab panes; `--dry-run` prints the herdr commands.
- Skill `herdr-crew` (`.agents/skills/herdr-crew/`, rendered to `.claude/` and `.cursor/`): triggers only on explicit "in herdr" / "visible" / "in a pane" asks.
- `tests/test_herdr_crew.py`: crew behaviour against a fake herdr.
- `scripts/agentic_install.py --target DIR [--dry-run] [--yes]` (stdlib): deterministic install / upgrade behind skill `adopt-base`. Copies `AGENTS.md`, `.agents/`, runtime scripts, docs, `overlays/_template`, `VERSION` / `CHANGELOG.md` → `docs/agentic-base/`; keeps per-app `model_*`, app-only skills / agents, the filled Stack section and the `agentic:env` block; regenerates the Subagent models table from role frontmatter; keeps a foreign `AGENTS.md` verbatim under "Project notes (preserved)"; skips app docs with the same name; runs the sync, adds `.agentic/` + `__pycache__/` to `.gitignore`, runs `scripts/agentic_doctor.py --target` when shipped. Idempotent.
- Upgrade from <= 0.5 (`.cursor/`-only installs): `.cursor/agents` `model:` → `model_cursor`; app-only `.cursor/skills/<name>` → `.agents/skills/<name>`; old `00-core` / `10-sdlc` / `15-orchestrator` rules, `.cursor/hooks/*` and `docs/adopt-dry-run.md` deleted only when byte-identical to a shipped v0.3–v0.5 file (embedded SHA-256), otherwise listed for review; stale `architect.md` removed; customized copies the sync now owns are saved to `.agentic/legacy/`.
- Sync renders `overlays/<stack>/rules/stack.mdc` → `.cursor/rules/90-stack.mdc` (manifest-owned, exactly one real overlay) and removes an unmodified `90-stack-placeholder.mdc`; a hand copy of the overlay rule is adopted, a differing hand-written `90-stack.mdc` is left alone with a warning.
- `tests/test_install.py`: fresh install into the smoke app, re-run no-op, re-sync preservation, foreign `AGENTS.md` / `CLAUDE.md`, upgrade from a synthesized v0.5.0 install. Sync tests for the stack rule.
- `scripts/agentic_doctor.py [--target DIR] [--json] [--no-write]` (stdlib, never installs anything): checks git / python3 (required; exit 1 if missing), rg, fd (`fdfind`), jq, bat (`batcat`), tree, fzf, curl, tmux, shellcheck, make, cc (gcc), unzip (recommended), the claude / codex / cursor-agent / herdr CLIs (optional, with herdr `integration status` for claude / codex) and worktrunk. Prints present / alias / missing with paths and install suggestions, and writes a deterministic Environment block (tool → invoke as, missing list, worktree mode, herdr) between the `agentic:env` markers of `AGENTS.md`. Run by `agentic_install.py` in the target and by skill `adopt-base`.
- `scripts/agentic_worktree.py` (stdlib): worktrunk detection (`wt` / `git-wt` binary on PATH, then `~/.cargo/bin` / Homebrew, verified via `--version`; `AGENTIC_WORKTRUNK=0|<path>` override) and create-or-reuse of a branch worktree — `wt switch [--create] <branch> [--base B] --no-cd`, else `git worktree add ../<repo>.<branch>`. Never removes worktrees.
- `herdr-crew spawn --worktree <branch> [--base B]`: the agent pane starts in that worktree (reused if it exists); `--dry-run` shows the tool, command and path; reports land in the worktree; `close` keeps worktrees and prints the remove command.
- Tests: `tests/test_doctor.py` (stub PATH: aliases, missing tools, worktrunk present / missing, herdr integrations, idempotent write, `--no-write`, missing git → exit 1), `tests/test_worktree.py` (git fallback on real temp repos, worktrunk detection), `--worktree` cases in `tests/test_herdr_crew.py`.

### Changed

- `AGENTS.md` is the single always-on contract for all clients; it absorbs the old `00-core`, `10-sdlc` and `15-orchestrator` Cursor rules (same rules, compressed, client-neutral).
- Subagent models table now has Claude / Cursor / Codex columns; models are edited in `.agents/agents/<role>.md`, then synced.
- README, `docs/workflow.md`, `docs/recommended-skills.md`, `docs/overlay-guide.md`, `docs/adopt-dry-run.md`, `docs/mcp.md`, `docs/cloud-and-automations.md`: client-neutral wording and `.agents/` paths.
- `docs/herdr.md` documents actual crew behaviour: pane reuse and split rule, exit codes, the report hand-off, the Codex first-run trust prompt.
- Skills `adopt-base` (runs the installer: dry-run, real run, review items, fill-stack-overlay, client hand-off) and `fill-stack-overlay` (stack rule and skill wired through the sync) rewritten for the `.agents/` layout.
- `docs/adopt-dry-run.md` (installer flow, smoke-app and v0.5.0 upgrade dry-runs), README install / upgrade, `docs/clients.md`, `docs/overlay-guide.md`, `overlays/_template/AGENTS.stack.md`, AGENTS.md Stack section: `90-stack.mdc` is rendered by the sync.
- `AGENTS.md` Preferred CLI tools / Worktrees, `docs/clients.md` (worktrunk install pointer, shell function vs binary, doctor), `docs/herdr.md` (`--worktree` documented), skills `herdr-crew` (worktrees) and `adopt-base` (new step: report the doctor output, suggest installs, never install).
- `agentic_install.py` ships `agentic_worktree.py` and never copies the template's own (machine-specific) `agentic:env` block into an app: a new app starts from the placeholder, an existing app keeps its block, then the doctor regenerates it.

### Fixed

- Git guard no longer matches `git push` etc. inside heredoc bodies or quoted strings (e.g. `cat > f <<'EOF' … git push … EOF`, `echo "do not git push"`, `rg 'git push'`). It matches `git` only at a command position and re-scans code a shell still executes (`bash -c` / `sh -c` / `eval` payloads, `$(…)` in double quotes, `bash <<EOF`). Global options `-c k=v` / `--flag` are now handled as well as `-C path`.

### Removed

- `.cursor/rules/00-core.mdc`, `10-sdlc.mdc`, `15-orchestrator.mdc` (folded into `AGENTS.md`).
- Hand-maintained `.cursor/agents/`, `.cursor/skills/`, `.cursor/hooks/` (now generated from `.agents/`; hook scripts live only in `.agents/hooks/`).

## [0.5.0] - 2026-10-15

### Fixed

- Subagent `description:` in `.cursor/agents/*.md` is now a single quoted line. Cursor's subagent loader read the YAML folded block (`>-`) literally, so every custom subagent showed `>-` as its description and could not be routed by intent. Skills are unaffected; keep agent descriptions single-line.

### Changed

- `adopt-base` no longer prompts for subagent models or needs the Cursor CLI (`agent models`): every role installs as `model: inherit` (Auto). Apps configure per-role models themselves in `.cursor/agents/<role>.md` + the `AGENTS.md` Subagent models table; re-sync still preserves them.

### Removed

- Codex CLI security backend: the `adopt-base` question, the `Backend` column in the `AGENTS.md` Subagent models table, and the Codex procedure in `.cursor/agents/security.md`. All roles run as normal Cursor subagents on Cursor models. It never worked in practice: `security` is `readonly: true`, which blocks shell commands, including `codex`.

## [0.4.0] - 2026-10-15

### Added

- `adopt-base` always prompts for subagent models: **Auto** (all `inherit`) or **choose per role** using real IDs from `agent models` (bracket parameters, e.g. `<id>[effort=high]`). Choices are written to each agent's `model:` frontmatter and mirrored in a new **Subagent models** table in `AGENTS.md`.
- Optional **Codex CLI** backend for `security`, asked at install only when `codex` is on `PATH` and off unless the user opts in: runs `codex review` (uncommitted / base / commit), validates each finding, and falls back to a normal review when Codex is missing or fails.

### Changed

- README install guide tightened; mentions the model prompt.
- `adopt-base` upgrade / re-sync preserves existing model choices and the Subagent models table.
- `verifier` now `readonly: false` so test / build runs can write caches and output (Cursor's readonly blocks state-changing shell); instructions still forbid editing repo files or running source-modifying commands. `security` stays readonly and notes the Codex CLI may need user approval.

### Fixed

- Secret-scan hooks no longer block URL credentials on `localhost` / `127.0.0.1` (local dev DB URLs, test fixtures).

## [0.3.0] - 2026-09-15

### Added

- P2 skills: `debug-incident`, `add-test`, `migrate-schema` (stack-agnostic playbooks; commands from overlay).
- P3 docs: `docs/cloud-and-automations.md`, `docs/adopt-dry-run.md`; tiny `examples/smoke-app` for adopt dry-run (template-only, not copied into apps).
- `adopt-base` copies the new docs; notes that `examples/` stays in the template.

### Changed

- `docs/recommended-skills.md`, README skills inventory, and `AGENTS.md` mention the new repeatable skills.
- Light `.cursor/BUGBOT.md` pointer to `debug-incident` / `add-test` when relevant.

## [0.2.0] - 2026-09-15

### Changed

- Lean orchestrator loop: explore → Plan mode or planner → builder → STOP; reviewer / security / verifier on request or ship (`15-orchestrator`, `AGENTS.md`, `docs/workflow.md`).
- Architecture role removed; architecture fit lives in Plan mode / planner at design-time and builder at implement-time. Stale `architect.md` deleted on adopt upgrade.
- `fill-stack-overlay` and overlay docs: **always** copy `stack-commands` into `.cursor/skills/stack-commands/` (Cursor indexes that path reliably).

### Added

- P0 failClosed hooks: dangerous-git gate + secret scan on Write/StrReplace and on prompt (`.cursor/hooks.json`, `.cursor/hooks/`).
- Optional Bugbot notes (`.cursor/BUGBOT.md`) for ship complements.
- `docs/mcp.md` — practical MCP / integrations guide; no baked project `mcp.json` with servers.
- Template `VERSION` (`0.2.0`) and this `CHANGELOG.md`; on adopt, copied to `docs/agentic-base/` in the target app.

### Fixed

- Stack commands skill pointer documents both overlay source of truth and `.cursor/skills/` runtime path.
