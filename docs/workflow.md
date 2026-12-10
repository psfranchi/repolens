# Workflow: lean loop (explore → plan → build → STOP)

Default path ends after build. Review, security, and verify run **on request** or when the user says ship / merge-ready.

## Lean loop

```
route-on-shape
  → explorer? (skill explore-codebase)
  → Plan mode OR planner? (never both for same ask; deny → planner)
  → builder
  → STOP — report — SUGGEST reviewer / security / verifier
```

Orchestrator never edits app code (always spawn builder) and never commit/push/amend. Rules: [`AGENTS.md`](../AGENTS.md). How to spawn a role or enter Plan mode in Claude Code / Cursor / Codex: the **Tool mapping** table in `AGENTS.md`.

## When to explore

Spawn **explorer** (skill `explore-codebase`) when the work needs:

- Codebase search, grep, “where is X?”
- Mapping a subsystem across many files
- Research before planning (patterns, ownership, existing APIs)

**Route-on-shape before the first broad read** — do not dump large greps into orchestrator or builder context.

**Naming:** role `explorer` and skill `explore-codebase` are the same job. Claude's built-in `Explore` agent is different — prefer our `explorer`.

Skip explore when the user already named the file and the change is local.

## When to plan

**Prefer Plan mode** (client-specific; see Tool mapping) for new nontrivial, ambiguous, or multi-phase work — **including after explore** — when there is still no approved plan. User must consent to the mode switch.

**Plan-mode deny fallback:** If Plan mode is declined/denied → spawn `planner` for the same ask. Do not stall.

**Spawn `planner`** only when (a) Plan mode was already denied this ask, (b) user said skip Plan mode, or (c) already mid-pipeline with an **active build** where flipping mode would interrupt. “After explore, before build” alone still prefers Plan mode.

**Never both** Plan mode and planner for the same user ask (deny fallback replaces Plan mode — it is not “both”). Choosing Plan mode vs planner is the **orchestrator’s** job.

Use a formal plan when any of these apply **and there is no approved plan yet**:

- Multiple files or layers change
- API / schema / auth behavior changes
- Ambiguous requirements or more than one valid approach
- Estimated work > ~15 minutes of agent work

Skip a formal plan for trivial one-file fixes with an obvious approach — still keep the change small and tested.

## Plan output (required shape)

1. Goal (one sentence)
2. Constraints / non-goals
3. Files likely touched
4. Steps (ordered; multi-phase when needed)
5. Risks / unknowns
6. Test plan (commands from overlay + cases — do not invent package-manager commands)
7. Acceptance criteria (checkable)

Do not implement during planning. **Plan mode and planner** both include architecture fit at design-time: prefer existing patterns; call out boundaries, modularity, and coupling; structure multi-phase work. No separate architecture role.

**User OK before build:** do not spawn `builder` until the user approves the plan (or says “build it”).

## Plan record

On user OK, the orchestrator saves the plan to `.agentic/plans/<yyyy-mm-dd>-<slug>.md` (planner output too). The file is the 7-part plan shape above plus a status table:

```
## Status
| Phase | State | Commit / notes |
|-------|-------|----------------|
| 1 …   | todo / doing / done / dropped | |
```

- Update the table at each phase STOP; add a final row for verification.
- Resuming work or starting a new session: read `.agentic/plans/` first (newest not-done plan).
- Claude Code and Codex show this automatically: a `SessionStart` hook (`.agents/hooks/resume-plan.py`) adds the newest plan with a `todo` / `doing` row to the session context. Cursor relies on the contract rule.
- Private by default: `.agentic/` is gitignored. To publish a decision, write a short note in `docs/` or `CHANGELOG.md`. Apps that want plans in git can move the folder themselves (not templated).
- Claude: Plan mode keeps its own copy in `~/.claude/plans/`; the `.agentic/plans/` file is the record.
- `.agentic/plans/` is per worktree: a builder in another worktree won't see main's plans unless pointed at them.

## Build

- Only after an approved plan (user OK / “build it”) or a clearly trivial one-file task.
- Follow the approved plan only.
- Prefer existing patterns; clear boundaries; atomic, clear, readable code (architecture discipline at implement-time).
- Behavior changes need tests (or `no test because: …`).
- Run project test/lint commands from the stack overlay after meaningful changes.
- If the plan is wrong (including structure/boundaries), stop and re-plan — do not silently expand scope or invent a parallel architecture role.
- Commits (only when the user asks): sole author = configured human git identity; no AI co-author trailers; never change git config. Enforced by the `block-dangerous-git` hook (AI trailers and identity overrides are denied) and by `"attribution": false` in `.claude/settings.json`.
- Builder is not a search engine — spawn explore for broad research.
- After build: **STOP**. Suggest `reviewer` / `security` / `verifier` — do not auto-run them.

## Review + security + verify (on demand)

Do **not** run by default after every build.

Run when the user asks for review / security / verify (or a PR review), **or** when they say ship / merge-ready (see ship gate below). A single R/S/V ask is **not** the full ship gate.

- `reviewer`: correctness, missing tests, unreadable/over-coupled structure, contract breaks, regressions. Not style nits.
- `security`: confirmed vulns with OWASP Top 10 mapping, mandatory secrets pass, severity + concrete fix.
- `verifier`: acceptance criteria with tests evidence; secrets check on diff (secrets → FAIL).

### Fix pass

Feed Critical/High findings to `builder` **verbatim**. No autonomous review→fix→review loops — user (or orchestrator on request) decides the next pass.

## Ship gate

Ship / merge-ready is a **separate** full gate — not the same as every R/S/V ask. Only when the user asks to ship or claims merge-ready:

1. `reviewer` + `security` (parallel OK)
2. `verifier` verdict PASS (or BLOCKED explained)
3. Skill `ship-checklist` before open/merge PR
4. **Optional (Cursor):** `/review-bugbot` and `/review-security` when available (complements to the in-repo crew; see `.cursor/BUGBOT.md`)

## Visible agents (herdr)

Built-in subagents are the default. When the user asks for agents "in crew", "use crew", "in herdr", "visible" or "in a pane", use skill `herdr-crew` — see [`docs/herdr.md`](herdr.md). Never auto-answer a blocked agent or approval prompt; ask the user.
