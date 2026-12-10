---
name: adopt-base
description: >-
  Install or upgrade this agentic template into an app repo via
  scripts/agentic_install.py (asks the commit options: AI attribution off /
  keep, commit identity guard on / off; dry-run first), then run
  fill-stack-overlay.
  Use when the user says adopt-base, install / apply / upgrade / re-sync the
  agentic base, "use this as the agentic template for ../app", wants the
  role agents, skills or safety hooks added to another project, or points at
  agentic_base as the template. Not for editing the template itself (edit
  .agents/ and run scripts/agentic_sync.py).
---

# Adopt agentic_base

## Goal

Install (or upgrade) this template into a target app **for the user** with the deterministic installer, then wire the stack overlay. Run commands from the **agentic_base** root (source); never hand-copy the file table.

```
Adopt progress:
- [ ] 1. Resolve target app path
- [ ] 2. Ask the commit options (attribution, commit guard, machine)
- [ ] 3. Dry-run the installer with those flags, show the summary
- [ ] 4. Real run
- [ ] 5. Report the doctor output (missing tools, worktrunk)
- [ ] 6. Resolve "Left for manual review" items with the user
- [ ] 7. fill-stack-overlay on the target (if no overlays/<stack>/)
- [ ] 8. Confirm the AGENTS.md Stack section
- [ ] 9. Tell the user how each client picks it up
```

## 1. Target

- Convention: this repo sits next to the apps (`…/projects/agentic_base` + `…/projects/my-app`), so targets are usually `../my-app`.
- Unclear or missing path → ask **once**.

## 2. Commit options

The installer only prompts in a terminal, and you run it without one, so **you** ask and pass the answers as flags. Never assume an answer; never skip this step on an upgrade.

Current values: read `<target>/.agents/config.json` if it exists (`{"attribution": "off"|"keep", "commit_guard": "on"|"off"}`). Missing file or key = default (`off` / `on`). Use the current value as the default answer and say so.

Ask, in one go:

1. **Commit attribution**: `off` (recommended; no AI `Co-authored-by` / "Generated with" lines, and the git hook denies commits that carry them) or `keep` (the client's default attribution is allowed).
2. **Commit identity guard**: `on` (recommended; the hook denies `git config` user/author/committer writes, `git -c user.*=`, `commit --author`, `GIT_AUTHOR_*` / `GIT_COMMITTER_*`) or `off`. push / reset --hard / clean -f / filter-branch / rebase guards are always on either way.
3. **This machine** (only on Claude Code, only when the answer to 1 is `off`, and only if `~/.claude/settings.json` lacks `"attribution": false`): also turn off Claude attribution in `~/.claude/settings.json` for every project? Recommended yes.

How to ask, per client:

- **Claude Code:** `AskUserQuestion`, one question per item, the recommended option first.
- **Cursor:** the `AskQuestion` tool when available.
- **Codex CLI:** `request_user_input` when available.
- **No question tool:** a numbered list in chat with the defaults shown, then **stop and wait** for the reply.

Map the answers to flags: `--attribution off|keep`, `--commit-guard on|off`, and `--machine-attribution yes|no` (pass `no` on Cursor / Codex and whenever item 3 wasn't asked).

## 3. Dry-run

```bash
python3 scripts/agentic_install.py --target ../my-app --dry-run \
  --attribution off --commit-guard on --machine-attribution no
```

Pass the same three flags in the dry-run and the real run. The summary includes `create` / `update .agents/config.json` and the `Config:` / `Machine:` lines; show them.

Show the user the summary: mode (fresh install / re-sync / upgrade from <= 0.5), files to create / update / delete, migrated models, skipped files, review items. Nothing is written.

## 4. Real run

```bash
python3 scripts/agentic_install.py --target ../my-app --yes \
  --attribution off --commit-guard on --machine-attribution no
```

What it does (details in the script docstring):

- Copies `AGENTS.md`, `.agents/` (agents, skills, hooks, rules), runtime scripts (`agentic_sync.py`, `herdr_crew.py` + `herdr-crew`, `agentic_worktree.py`, `agentic_doctor.py`), docs (`workflow`, `overlay-guide`, `recommended-skills`, `mcp`, `cloud-and-automations`, `clients`, `herdr`), `overlays/_template/`, `VERSION` + `CHANGELOG.md` → `docs/agentic-base/`, and `.cursor/BUGBOT.md` / `90-stack-placeholder.mdc` only when absent.
- Writes `.agents/config.json` (the commit options; the sync and the git hook read it). With `--machine-attribution yes`, also sets `"attribution": false` in `~/.claude/settings.json`, keeping the other keys.
- Keeps per-app state: `model_*` in `.agents/agents/<role>.md`, app-only skills and agents, the filled **Stack** section, the `agentic:env` block (the template's own block is never shipped: a new app starts from the placeholder). The **Subagent models** table is regenerated from the role frontmatter.
- Foreign `AGENTS.md` (not ours): ours is written and theirs is kept verbatim under `## Project notes (preserved)` (+ backup in `.agentic/backup/AGENTS.md`). A user-owned `CLAUDE.md` is never overwritten (sync warns if it lacks `@AGENTS.md`). An app doc with the same name but a different title is skipped.
- Upgrade from <= 0.5 (`.cursor/`-only install): `.cursor/agents/<role>.md` `model:` → `model_cursor`; app-only `.cursor/skills/<name>` → `.agents/skills/<name>`; old `00-core` / `10-sdlc` / `15-orchestrator` rules, `.cursor/hooks/*` and `docs/adopt-dry-run.md` deleted only when byte-identical to a shipped version; stale `architect.md` removed. Customized copies the sync now overwrites are saved in `.agentic/legacy/`.
- Runs `scripts/agentic_sync.py --target`, adds `.agentic/` + `__pycache__/` to `.gitignore`, runs `scripts/agentic_doctor.py --target` (fills the app's `agentic:env` block for this machine).
- Idempotent: a second run reports `0 change(s)`.

Not copied: `examples/`, `tests/`, `docs/adopt-dry-run.md`, `docs/chat-handoff*`, `scripts/agentic_install.py`.

## 5. Doctor report

The installer output ends with the doctor's table (also: `python3 ../my-app/scripts/agentic_doctor.py --target ../my-app --no-write`). Tell the user:

- **Missing tools**, required (git, python3 — the doctor exits 1) vs recommended (rg, fd, jq, bat, tree, fzf, curl, tmux, shellcheck, make, cc, unzip) vs optional agent CLIs; Debian aliases (`fdfind`, `batcat`) count as present.
- **Worktrunk**: present (path, version) or missing → suggest installing it (<https://github.com/max-sixty/worktrunk>, see `docs/clients.md`); until then worktrees use plain `git worktree`.
- **herdr** integrations for claude / codex when herdr is installed.

Suggest install commands; **never install packages yourself**. After the user installs something, re-run the doctor to refresh the block.

## 6. Review items

For each "Left for manual review" line, show it and decide with the user — typically: merge the useful part of a modified old rule into the app's `AGENTS.md` (project notes) or `.agents/`, then delete it; compare a `.agentic/legacy/` backup with the new file. Never delete modified files without the user's OK.

## 7. Stack overlay

If the installer says "run skill fill-stack-overlay", follow skill **`fill-stack-overlay`** on the **target** app.

## 8. Stack section

Check the target `AGENTS.md` **Stack** section names the overlay and its paths (fill-stack-overlay sets it).

## 9. Hand-off

Tell the user:

- Keep working in the **app** repo.
- **Claude Code:** open the app; run `/agents` (or restart) to load the roles.
- **Codex CLI:** one-time folder trust + hooks review in the TUI (repeat after `.codex/hooks.json` changes).
- **Cursor:** reads `AGENTS.md` + `.cursor/` (rules, agents, skills, hooks) — nothing to do.
- **Attribution `off`:** relay the installer's notes. **Cursor:** turn off commit attribution in Cursor Settings (UI setting; the hook still blocks the trailer on agent shell commits). **Codex:** attribution is a workspace setting with no local key; the hook blocks the trailer either way. **Claude:** covered by `.claude/settings.json` (and `~/.claude/settings.json` if item 3 was yes).
- Options can be changed later by re-running adopt-base (or editing `.agents/config.json` and running `python3 scripts/agentic_sync.py`).

## Models

Never ask about models (the commit options in step 2 are the only questions). Every role installs as `inherit`; apps set per-role models later in `.agents/agents/<role>.md` (`model_claude` / `model_cursor` / `model_codex`) and re-sync. Re-runs preserve them.
