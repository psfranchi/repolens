---
name: herdr-crew
description: >-
  Run role agents (explorer, builder, reviewer ...) visibly in herdr panes
  via scripts/herdr-crew; Claude by default, Codex with --kind codex. Opt-in
  only: use when the user says "in crew", "use crew", "in herdr", "herdr
  crew", "visible", "in a pane", "spawn <role> in herdr" or "use codex in a
  pane". Never otherwise; built-in subagents are the default dispatch.
---

# herdr crew (visible role agents)

**When:** the user explicitly wants agents they can watch: "in crew", "use crew" (e.g. "explore X in crew", "use crew to build it", "2 builders in crew"), "in herdr", "visible", "in a pane", "herdr crew", "spawn X in herdr", "use codex in a pane".
**Not when:** none of those were said. Then spawn roles with the client's subagent tool (`AGENTS.md` Dispatch / Tool mapping). A quick headless Codex subtask is `codex exec -s read-only "…"`, not a pane.

Requires running inside herdr (`HERDR_ENV=1`); outside, say so and stop (`scripts/herdr-crew up` prints how to start a session). Raw pane / tab / workspace control is the global `herdr` skill. Details: `docs/herdr.md`.

## Cheat sheet

| Do | Command |
|----|---------|
| Start a role, give it a task, get a report | `scripts/herdr-crew spawn <role> --task "…" [--timeout MS]` |
| Same, Codex engine | `scripts/herdr-crew spawn <role> --kind codex --task "…"` |
| Engine picked by the advisor (`dispatch.advisor` in `.agents/config.json`; unset → caller's engine). Read-only roles only: a write role stays on the caller's engine and prints the suggestion; relay it, use `--kind <engine>` only after the user confirms | `scripts/herdr-crew spawn <role> --kind auto [--from claude\|codex] --task "…"` |
| Headless, outside herdr (default engine: the caller's) | `scripts/agent-run <role> [--kind auto\|claude\|codex] --task "…" [--dry-run]` |
| Start idle (task later) | `scripts/herdr-crew spawn <role> [--name N]` |
| Parallel builder in its own worktree | `scripts/herdr-crew spawn builder --worktree <branch> [--base B] --task "…"` |
| Follow-up | `scripts/herdr-crew ask <name> "…" --report` (without `--report`: prompt only) |
| See its screen | `scripts/herdr-crew read <name> [--lines N]` |
| Who is running | `scripts/herdr-crew list` |
| Clean up | `scripts/herdr-crew close <name>` / `close --all` |
| Preview without running | add `--dry-run` |
| Extra agent CLI args | after `--` on `spawn` |

Agents go into one `crew` tab of the current workspace, never stealing focus. Names default to the role (`builder`, then `builder-2`, …).

## Result hand-off

1. `--task` / `--report` waits until the agent settles, then prints a preview and a final line `Report: <path>` (`.agentic/runs/<name>-<timestamp>.md`, gitignored).
2. Read that file and summarize it for the user. Do not paste the whole report unless asked.
3. Default timeout is 10 minutes. On timeout the agent keeps working: check later with `list` / `read`, then read the report path the error printed.

## Blocked agents (exit code 3)

- herdr-crew prints the agent's screen and stops. **Never** answer approvals, trust prompts or questions for the user: no `send-keys`, no `ask` to approve.
- Tell the user what the screen shows and which pane it is in; they handle it in herdr. Then continue with `ask <name> … --report`.
- Expected the first time: Codex asks "Trust this folder?" for a new repo; a Claude login or trust prompt behaves the same.

## Cleanup

- `close` only ever touches panes inside the `crew` tab (it refuses anything else, and never the calling pane).
- Ask the user before closing agents they may be watching or still using. `close --all` also removes the `crew` tab.
- Worktrees (`--worktree`) are never removed by herdr-crew; `close` prints `wt remove <branch>` / `git worktree remove <path>`. Removing or merging is the user's call — agents never merge or push.

## Worktrees

Only when the user asks, or for parallel builders. `--worktree <branch>` reuses the branch's worktree if it exists, else creates it with worktrunk (`wt switch --create … --no-cd`) when installed, else `git worktree add ../<repo>.<branch>`. The report lands in `<worktree>/.agentic/runs/`. `--dry-run` shows which tool and path it would use. Details: `docs/herdr.md`.

## Codex notes

- Sandbox follows the role: readonly roles get `-s read-only`, others `-s workspace-write`.
- Codex has no per-role CLI flag, so spawn first sends `ROLE: <role>` and a pointer to `.codex/agents/<role>.toml`.
- A read-only Codex cannot write the report file. It replies with the report between `BEGIN REPORT` / `END REPORT`, and herdr-crew saves it to the report path. Long lines may be hard-wrapped at pane width.
