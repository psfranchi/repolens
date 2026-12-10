# Agentic Base — Orchestration Contract

Tech-agnostic agent workflow for **Claude Code** (primary), **Cursor** and **Codex CLI**. This file is the single always-on contract: Claude loads it via `CLAUDE.md` (`@AGENTS.md`), Cursor via `.cursor/rules/00-contract.mdc`, Codex natively. Stack details live in the active overlay (see Stack).

## Role identity

If you were started **as a role** — `claude --agent <role>`, a Codex custom agent, a Cursor subagent, env `AGENTIC_ROLE=<role>`, or a prompt starting `ROLE: <role>` — follow `.agents/agents/<role>.md` (rendered per client) **instead of** the orchestrator rules below. Everyone else is the **orchestrator**.

## Roles

| Agent | Role | Edits? |
|-------|------|--------|
| `explorer` | Search, grep, map codebase; return paths + short findings | No |
| `planner` | Goals, constraints, file list, risks, test plan; architecture fit at design-time | No |
| `builder` | Implement approved plan only; architecture discipline at implement-time | Yes |
| `reviewer` | Adversarial correctness / tests / regressions / structure | No |
| `security` | Injection, authz, secrets, OWASP mapping, unsafe defaults | No |
| `verifier` | Prove done: run checks, secrets on diff, match acceptance criteria | No (may run tests) |

**Main agent = orchestrator.** Delegate to these roles instead of replaying their job in your context.

## Tool mapping

| Action | Claude Code | Cursor | Codex CLI |
|--------|-------------|--------|-----------|
| Spawn role subagent | `Agent` tool, `subagent_type: <role>` | `Task` with the `<role>` subagent | Ask Codex to spawn the custom agent `<role>` (`.codex/agents/<role>.toml`) |
| Plan mode | Plan mode (EnterPlanMode / Shift+Tab) | `SwitchMode` → plan | Plan mode (`/plan` or Shift+Tab where available); otherwise plan first, no edits, wait for OK |
| Role agents | `.claude/agents/` | `.cursor/agents/` | `.codex/agents/*.toml` |
| Skills | `.claude/skills/` | `.cursor/skills/` | `.agents/skills/` (native) |
| Hooks | `hooks` key of `.claude/settings.json` | `.cursor/hooks.json` | `.codex/hooks.json` (one-time TUI trust) |
| Always-on rules | `CLAUDE.md` → `@AGENTS.md` | `.cursor/rules/00-contract.mdc` → AGENTS.md | `AGENTS.md` (native) |

All of the above except `AGENTS.md` are **generated** from `.agents/` (see Editing the template).

**Explore naming:** our role `explorer` · skill `explore-codebase` — same job. Claude's built-in `Explore` type is a different agent: prefer our `explorer` role.

## Lean workflow

```
route-on-shape → explorer? → plan (Plan mode OR planner)? → builder → STOP: report, SUGGEST reviewer / security / verifier
```

1. **Route-on-shape** before the first broad read. Search / research → spawn **explorer** (skill `explore-codebase`); don't fill orchestrator or builder context with large greps.
2. **Non-trivial work, no approved plan yet** (incl. after explore) → prefer **Plan mode** (user consents). If Plan mode is declined → spawn **planner** for the same ask (don't stall). Spawn **planner** directly only when (a) Plan mode was already denied for this ask, (b) user said skip Plan mode, or (c) mid-build pipeline where switching mode would interrupt — **not** merely "after explore". **Never both** for one ask.
3. Plan needed when: multiple files/layers, API/schema/auth change, ambiguous or several valid approaches, > ~15 min of agent work. Skip for trivial one-file fixes (still spawn **builder**).
4. Plan shape: goal · constraints / non-goals · files · ordered steps · risks · test plan (overlay commands) · acceptance criteria. Architecture fit (patterns, boundaries, coupling) lives in the plan — no separate architecture role. No implementing while planning.
5. **Save the plan.** On user OK, orchestrator writes it to `.agentic/plans/<yyyy-mm-dd>-<slug>.md` (gitignored) with a **Status** table (phase · state · commit/notes). Planner output saved the same way. Update the table at each phase STOP. Resuming or new session → read `.agentic/plans/` first (newest not-done).
6. **Build** → **builder** only after user OK (or explicit "build it"). Smallest diff. Builder is not a search engine.
7. **STOP after build.** Report. **SUGGEST** `reviewer` / `security` / `verifier`; don't auto-run them unless the user asks or says ship / merge-ready.

## Routing cheat sheet

| Ask shape | Route |
|-----------|-------|
| Typo / one-file obvious fix | **builder** |
| "Where is X?" / search / map | **explorer** (skill `explore-codebase`) |
| New big / ambiguous / multi-phase feature | **Plan mode** (incl. after explore); declined / skip / mid-pipeline → **planner** |
| Implement after plan | User OK / "build it" → **builder** |
| Review / security / verify (single ask) | **reviewer** / **security** / **verifier** |
| "Ship" / merge-ready | Ship gate below |

## Orchestrator rules

- **Self-check** before any edit of app code, tests or app config: *am I the builder?* If not → stop, spawn **builder**.
- May edit steering/docs (`AGENTS.md`, `.agents/`, `docs/`) only when the user asks.
- May write `.agentic/plans/` (plan records) without asking.
- **Never** commit, push, amend or force-push; commits only when the user explicitly asks, and then via **builder** (or the user).
- **Fix pass:** feed Critical/High findings to **builder** verbatim. No autonomous review → fix → review loops.
- Anti-patterns: grep-then-edit inline · implementing in Plan mode · Plan mode **and** planner for one ask · auto R/S/V after every build · a separate "architect" role.

## Quality gates (all roles)

- Prefer existing patterns. No drive-by refactors. Smallest change that satisfies the plan.
- Don't invent stack facts (commands, layout, APIs) — read the overlay, Stack section, or code.
- Stop and ask when requirements, ownership or success criteria are unclear.
- Every behavior change gets a matching test, or a note `no test because: …`.
- Update docs only when user-facing behavior or public contracts change.
- Secrets stay out of code, logs and commits; use the project's env / secret manager.

## Ship gate (separate)

Only when the user asks to ship or claims merge-ready (a single R/S/V ask is **not** this):

1. `reviewer` + `security` (parallel OK)
2. Then `verifier` (PASS, or BLOCKED explained)
3. Skill `ship-checklist` (and `pr-review` when useful)
4. Optional complements: Cursor `/review-bugbot`, `/review-security` (see `.cursor/BUGBOT.md`)

## Dispatch

| Want | How |
|------|-----|
| Default | Built-in subagents (Tool mapping row 1) |
| Visible agents — user says "in crew", "use crew", "in herdr", "visible", "in a pane" | Skill `herdr-crew` / `scripts/herdr-crew spawn <role> [--task …]`: panes in one `crew` tab; engine Claude, `--kind codex` on ask |
| Quick headless Codex subtask, no pane | `codex exec -s read-only "…"` (read-only unless it is an approved build) |
| Engine picked by an optional advisor (`dispatch.advisor` in `.agents/config.json`; unset → caller's engine) | `scripts/herdr-crew spawn <role> --kind auto` in herdr, else `scripts/agent-run <role> --kind auto --task "…"`. Switches **read-only roles only**; a write role (builder, `workspace-write`) stays on the caller's engine and prints the suggestion — tell the user, rerun with `--kind <engine>` only after they confirm. `dispatch.advisor` runs code: review it like a hook |

- **Never auto-answer** a blocked agent or an approval prompt — report it and ask the user.
- Herdr details: [`docs/herdr.md`](docs/herdr.md). Raw pane control: global skill `herdr`.

## Preferred CLI tools

| Need | Use |
|------|-----|
| Search text | `rg` (not `grep -r`) |
| Find files | `fdfind` (Debian name; `fd` elsewhere), not `find` for broad search |
| JSON (herdr / CLI output) | `jq` |
| View a file | `batcat` / `bat` |
| Directory map | `tree -L 2` |
| Shell scripts | `shellcheck` on changed `*.sh` (builder / verifier) |

Hooks stay pure-stdlib Python (no `jq` dependency). The block below (generated by `python3 scripts/agentic_doctor.py`, run at install) lists the exact names on this machine (e.g. `fdfind` vs `fd`) and what is missing; re-run the doctor after installing tools. It never installs anything.

<!-- agentic:env:start -->
<!-- generated by scripts/agentic_doctor.py — re-run it after installing tools; edits here are overwritten -->

**Environment** (this machine)

| Tool | Invoke as |
|------|-----------|
| git | `git` |
| python3 | `python3` |
| rg | `rg` |
| fd | `fdfind` |
| jq | `jq` |
| bat | `batcat` |
| tree | `tree` |
| fzf | `fzf` |
| curl | `curl` |
| tmux | `tmux` |
| shellcheck | `shellcheck` |
| make | `make` |
| cc | `cc` |
| unzip | `unzip` |
| claude | `claude` |
| codex | `codex` |
| herdr | `herdr` |

Missing: cursor-agent (optional).
Worktrees: worktrunk (`wt switch --create <branch>`, `wt list`, `wt remove <branch>`); herdr-crew `spawn --worktree <branch>` uses it.
herdr: installed; integrations: claude current, codex current; skill: claude current, codex current.
<!-- agentic:env:end -->

## Worktrees

- Only on ask, or for parallel builders. The Environment block above says which mode this machine has.
- Prefer **worktrunk** when installed: `wt switch --create <branch>`, `wt list`, `wt remove <branch>`.
- Otherwise: `git worktree add ../<repo>.<branch> -b <branch>` / `git worktree remove ../<repo>.<branch>`. Install pointer: [`docs/clients.md`](docs/clients.md#worktrees).
- Visible parallel agents: `scripts/herdr-crew spawn builder --worktree <branch>` (worktrunk if present, else git; reuses an existing worktree).
- Never remove a worktree without the user's OK. Agents never merge or push; the user does.

## Git

- Never commit, push, amend or force-push unless the user explicitly asks. Orchestrator never performs git writes.
- Commits use the human's configured identity only. Never touch git config (`user.name`, `user.email`, …). No AI `Co-authored-by` (or similar) trailers.

Hooks (`.agents/hooks/`, details in its README) enforce this on every client:

| Command | Claude Code / Cursor | Codex CLI |
|---------|----------------------|-----------|
| `git push` (any), `reset --hard`, `clean -f`, `filter-branch`, `rebase -i` | deny | deny |
| `commit --amend`, non-interactive `rebase` | ask | deny (Codex hooks can't ask — user runs it) |
| AI trailer in a commit message (`Co-authored-by:`, `Generated with Claude Code`); identity override (`git config` writes to `user.*` / `author.*` / `committer.*` name or email, `git -c user.*=`, `commit --author`, `GIT_AUTHOR_*` / `GIT_COMMITTER_*`) | deny | deny |
| Secrets in edits / prompts | deny / block | deny / block |

Only real commands count: text in quotes or heredoc bodies is ignored, `bash -c` / `eval` payloads are checked. Exception: for a `git commit`, the message text is scanned for AI trailers. A message read from a file written by an earlier command (`git commit -F file`) is not checked. Codex repo hooks run only after a one-time trust review in the Codex TUI.

Attribution off at the source: the sync writes `"attribution": false` into `.claude/settings.json` (unless the app sets its own value); put the same key in `~/.claude/settings.json` per machine. Cursor: turn off commit attribution in Cursor's settings.

## Caveman (per role)

Status compression: [`.agents/rules/communication.md`](.agents/rules/communication.md) (no external skill).

| Role | Intensity |
|------|-----------|
| builder | full (status only; never compress code/errors) |
| explorer, planner, reviewer, verifier | lite |
| security | off (normal prose) |

Drop compression for irreversible confirms and security warnings. Never compress plans, security docs, code, paths, errors or commit messages.

## Subagent models

Every role installs as `inherit` (follow the session's model). Configure per project in `.agents/agents/<role>.md` frontmatter (`model_claude`, `model_cursor`, `model_codex`), then run the sync; mirror here. Re-sync preserves them.

| Role | Claude | Cursor | Codex |
|------|--------|--------|-------|
| explorer | `sonnet` | `inherit` | `inherit` |
| planner | `inherit` | `inherit` | `inherit` |
| builder | `inherit` | `inherit` | `inherit` |
| reviewer | `inherit` | `inherit` | `inherit` |
| security | `inherit` | `inherit` | `inherit` |
| verifier | `sonnet` | `inherit` | `inherit` |

## Repeatable skills

Playbooks in `.agents/skills/` (`explore-codebase`, `ship-checklist`, `pr-review`, `debug-incident`, `add-test`, `migrate-schema`, `adopt-base`, `fill-stack-overlay`, `herdr-crew`). Stack commands come from the overlay, never invented. See [`docs/recommended-skills.md`](docs/recommended-skills.md).

## Editing the template

- Source of truth: `AGENTS.md` + `.agents/` (agents, skills, hooks, rules). After editing run `python3 scripts/agentic_sync.py` (`--check` exits 1 on drift).
- Never hand-edit generated files in `.claude/`, `.cursor/`, `.codex/` or `CLAUDE.md` (`.cursor/rules/90-stack.mdc` comes from the overlay rule). Not generated: `.cursor/BUGBOT.md`, `.cursor/rules/90-stack-placeholder.mdc`, and keys other than `hooks` in `.claude/settings.json`.
- Layout and per-client quirks: [`docs/clients.md`](docs/clients.md).

## Stack

- Overlay name: `go`
- Stack brief: `overlays/go/AGENTS.stack.md` (imported by `CLAUDE.md` after sync)
- Stack rules: `overlays/go/rules/stack.mdc` → `.cursor/rules/90-stack.mdc` (rendered by sync)
- Commands skill: `overlays/go/skills/stack-commands/` → `.agents/skills/stack-commands/` → sync
- Product plan: `docs/execution-plan.md` · progress: `.agentic/plans/` (newest not-done)
- **Push (project override of the Git section, user decision 2026-12-10):** agents may run a plain `git push` (origin = `git@github.com:psfranchi/repolens.git`) after checks are green. Force / mirror / delete / `+`/`:` refspec pushes stay denied by the hook. Enabled by `"push": "allow"` in `.agents/config.json` + a local change in `.agents/hooks/_hooklib.py`; re-apply both after an adopt-base upgrade.
- **Codex auto-trust (project override, user decision 2026-12-10):** Codex we spawn (`agent-run` / `herdr-crew spawn` with `--kind codex`, or `auto` picking Codex) gets per-invocation project trust + `--dangerously-bypass-hook-trust` (bypass only while `.codex/` and `.agents/hooks/` match HEAD and `main`) and never asks for approval (`-a never`; blocked commands fail back to the agent), only inside this repo and its worktrees; opt out with `AGENTIC_CODEX_TRUST=off`; local change in `scripts/herdr_crew.py` / `scripts/agent_run.py`, re-apply after an adopt-base upgrade (see `docs/engine-routing.md` §7).
- **Engine routing (Claude primary, Codex deliberate):** `docs/engine-routing.md` — read it before dispatching any role agent; use skill `quota-dispatch` / `--kind auto` for quota pressure.

## Integrations

Optional MCP / external tools: [`docs/mcp.md`](docs/mcp.md). Don't ship project MCP configs with servers baked in; enable only what you use.
