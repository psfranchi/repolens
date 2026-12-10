# Clients: Claude Code, Cursor, Codex

One source (`AGENTS.md` + `.agents/`) renders native config for every client. Claude Code is the primary client; Cursor and Codex are supported from the same files.

## Layout

| Path | Owner | Notes |
|------|-------|-------|
| `AGENTS.md` | you | Always-on contract; read by all three clients |
| `.agents/agents/<role>.md` | you | Tool-neutral role body; frontmatter `name`, `description` (single line), `readonly`, `model_claude`, `model_cursor`, `model_codex` |
| `.agents/skills/<name>/` | you | Codex reads this natively; copied to `.claude/skills/` and `.cursor/skills/` |
| `.agents/hooks/` | you | Stdlib Python hooks; each script takes `--client claude\|cursor\|codex` ([README](../.agents/hooks/README.md)) |
| `.agents/rules/<name>.md` | you | On-demand rules; rendered to `.cursor/rules/20-<name>.mdc` |
| `.agents/.sync-manifest.json` | sync | Files the sync owns; anything not listed is never touched |
| `CLAUDE.md` | sync | `@AGENTS.md` (+ `@overlays/<stack>/AGENTS.stack.md`) and Claude notes |
| `.claude/agents/`, `.claude/skills/` | sync | readonly roles get `disallowedTools: Edit, Write, NotebookEdit` |
| `.claude/settings.json` | merged | Sync owns only the `hooks` key; other keys are yours |
| `.cursor/agents/`, `.cursor/skills/`, `.cursor/hooks.json` | sync | |
| `.cursor/rules/00-contract.mdc`, `20-communication.mdc` | sync | `00-contract` is the only always-apply rule (points at AGENTS.md) |
| `.cursor/rules/90-stack.mdc` | sync | Rendered from `overlays/<stack>/rules/stack.mdc` when exactly one real overlay exists; a differing hand-written file is left alone (warning) |
| `.cursor/BUGBOT.md`, `.cursor/rules/90-stack-placeholder.mdc` | you | Not generated; the sync deletes the placeholder only if unmodified, once `90-stack.mdc` renders |
| `.codex/agents/<role>.toml`, `.codex/hooks.json` | sync | |

## Sync

```bash
python3 scripts/agentic_sync.py                      # render into this repo
python3 scripts/agentic_sync.py --check              # exit 1 on drift / missing / stale
python3 scripts/agentic_sync.py --target ../my-app   # render into an app (agentic_install.py does this)
python3 scripts/agentic_sync.py --clients claude     # subset; other clients' files are kept
```

- Deterministic and idempotent: a second run writes nothing.
- Files the sync used to own but no longer renders (e.g. a deleted skill) are removed; user extras are never touched.
- `model_*` values in a target's `.agents/agents/` are preserved on re-sync.
- **User-owned `CLAUDE.md`:** if `CLAUDE.md` exists and is not in the manifest, the sync leaves it alone and warns when it lacks `@AGENTS.md`. To take over a generated one, drop it from the manifest and edit it.

## Install / upgrade

`python3 scripts/agentic_install.py --target ../my-app [--dry-run] [--yes]` (skill `adopt-base`) copies the template into an app, keeps per-app models / extras / Stack section, upgrades `.cursor/`-only (<= 0.5) installs, then runs the sync. Walkthrough: [`adopt-dry-run.md`](adopt-dry-run.md).

## Per-client quirks

### Claude Code

- Agents load at session start: after a sync run `/agents` or restart Claude Code.
- Run a role directly: `claude --agent <role>`.
- Built-in `Explore` ≠ our `explorer` role; prefer `explorer`.
- Hooks run via `$CLAUDE_PROJECT_DIR/.agents/hooks/…` and support deny **and** ask.

### Cursor

- Reads `AGENTS.md` and `.cursor/rules/00-contract.mdc`; role subagents via `Task`, plan via `SwitchMode` → plan.
- Hooks are `failClosed`: a crashing hook blocks the action (recovery steps in the hooks README).
- Cursor may also scan `.claude/skills` / `.agents/skills` and list skills twice — **unverified**. If you see duplicates, drop `.cursor/skills` from the render.

### Codex CLI (verified against 0.172)

- Reads `AGENTS.md`, `.agents/skills/`, `.codex/agents/*.toml`, `.codex/hooks.json`.
- Agent TOML keys: `name`, `description`, `developer_instructions`, optional `model` (omitted for `inherit`), `sandbox_mode = "read-only"` for readonly roles.
- Hooks need a **trusted** project plus a one-time **hook review** in the TUI ("Hooks need review"), repeated whenever `.codex/hooks.json` changes. Until then they do not run (fail open).
- Hooks cannot **ask**: `permissionDecision` supports only `deny`, so `commit --amend` and non-interactive `rebase` are denied with a "needs user confirmation" reason — the user runs them.
- Headless subtask: `codex exec -s read-only "…"`.

## Worktrees

Only on ask or for parallel builders; agents never merge or push.

- **worktrunk** (preferred, <https://github.com/max-sixty/worktrunk>): `wt switch --create <branch>` (`-x claude` to launch an agent in it), `wt list`, `wt remove <branch>`.
- Fallback: `git worktree add ../<repo>.<branch> -b <branch>` and `git worktree remove ../<repo>.<branch>`.
- Visible parallel agents: `scripts/herdr-crew spawn builder --worktree <branch>` creates or reuses the worktree (worktrunk if found, else git) and starts the pane there ([herdr.md](herdr.md#worktrees-spawn---worktree-branch)).

**Installing worktrunk** (optional; nothing here installs it): follow the install steps at <https://github.com/max-sixty/worktrunk> (cargo or Homebrew), then set up the shell integration (`wt config shell init` / `wt config shell install`) so `wt switch` can `cd`. That shell function is only for interactive use: scripts need the **binary** — on PATH, or in `~/.cargo/bin` / Homebrew, where `scripts/agentic_worktree.py` also looks. Without it everything falls back to plain `git worktree`.

### Doctor

`python3 scripts/agentic_doctor.py [--target DIR] [--json] [--no-write]` checks git, python3 (required), rg, fd / `fdfind`, jq, bat / `batcat`, tree, fzf, curl, tmux, shellcheck, make, cc / gcc, unzip (recommended), the claude / codex / cursor-agent / herdr CLIs (optional; herdr `integration status` for claude / codex) and worktrunk. It prints present / alias / missing with paths, suggests installs for missing tools (never installs anything) and writes the generated **Environment** block between `<!-- agentic:env:start -->` / `<!-- agentic:env:end -->` in `AGENTS.md`: tool → invoke-as table, missing list, the worktree mode and herdr status. No timestamps or versions, so a re-run on an unchanged machine is a no-op. Exit 1 only when git or python3 is missing. `agentic_install.py` runs it in the target after every install; the template's own block is never shipped (a new app starts from the placeholder).
