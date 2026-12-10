---
name: explore-codebase
description: >-
  Spawn the readonly explorer subagent (our explorer role, not the built-in
  Explore) for search, grep, locating files and symbols, and mapping how a
  subsystem works, so the main and builder context stay small. Use when the
  user asks "where is X", "how does X work", "what calls / uses X", "find
  all ...", "map / understand this codebase", or before planning or building
  when the relevant files are not known yet. Use instead of running several
  broad rg / fdfind searches or reading many files yourself.
---

# Explore codebase (context-saving)

## Goal

Offload **search and research** to an isolated **explore** subagent. Return a short map of findings to the parent. Do **not** dump huge file contents into builder or orchestrator context.

## Naming

| Label | What it is |
|-------|------------|
| `explorer` | Role / agent file (`.agents/agents/explorer.md`, rendered per client) |
| spawn explorer | Claude `Agent` (`subagent_type: explorer`) · Cursor `Task` (`explore`) · Codex subagent `explorer` |
| skill `explore-codebase` | This skill — when/how to spawn |

Same job; three names. Prefer this skill + spawning the explorer so the main agent does not broad-grep itself.

## Route-on-shape (before first broad read)

If the task shape is search / map / “where is X?”, spawn explore **before** the first large grep or multi-file read in the parent context.

## When to use (spawn explore)

Spawn the explorer when any of these apply:

- Grep / ripgrep / “find all usages”
- “Where is X defined / configured?”
- Map a package, feature, or data flow across many files
- Compare patterns before planning
- Research outside a single known file (docs, configs, tests, sibling packages)

**Skip** explore for:

- One known path the user already named
- Trivial single-file edits with an obvious location
- After explore already returned enough for the next step

## How to invoke

Main agent / orchestrator:

1. Spawn the **explorer** subagent (see Naming for the per-client call).
2. Set thoroughness: `quick` | `medium` | `very thorough` (default medium for feature work).
3. Prompt must include: question, repo path hints, what to return (paths + 1-line why each).
4. Prefer **parallel** explores for independent questions.
5. Consume the summary; then route per `AGENTS.md`: for new nontrivial work still without an approved plan, **prefer plan mode** (unless plan mode already denied / user said skip it / active build pipeline would be interrupted — then spawn `planner`). Spawn `builder` only after user OK (or “build it”) / trivial scope. Do not re-search the same ground in builder.

## What explore should return

```markdown
## Answer
[2–5 sentences]

## Key paths
- `path` — why it matters

## Notes / risks
- ...
```

No code edits. No commits.

## Relationship to other roles

| Need | Role / skill |
|------|----------------|
| Search / map / research | **explore** / **explorer** (this skill) |
| Design approach + structure / boundaries | Prefer plan mode; spawn `planner` only per `AGENTS.md` exceptions |
| Implement approved plan | `builder` (architecture discipline at implement-time) |
| Adversarial review | `reviewer` / `security` (on request or ship) |
| Prove done | `verifier` (on request or ship) |

Builder must not substitute for explore on broad searches.
