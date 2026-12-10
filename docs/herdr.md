# herdr: visible agents in panes

[herdr](https://herdr.dev) is a terminal multiplexer for coding agents: workspaces, tabs and panes, with agent state (working / idle / blocked) tracked per pane. Here it is the **opt-in** way to watch role agents work. Built-in subagents stay the default.

## When

Only when the user asks: "in crew", "use crew", "in herdr", "visible", "in a pane", "spawn … in herdr", "use codex in a pane". Otherwise spawn roles with the client's subagent tool (`AGENTS.md` Tool mapping).

## One-time setup (global, per machine)

```bash
mkdir -p ~/.claude/skills/herdr ~/.agents/skills/herdr
herdr --skill > ~/.claude/skills/herdr/SKILL.md    # Claude Code
herdr --skill > ~/.agents/skills/herdr/SKILL.md    # Codex
herdr integration install claude                   # agent state hooks (working/idle/blocked)
herdr integration install codex
herdr integration status
```

`python3 scripts/agentic_doctor.py` checks these: integrations and both skill files (`current` / `outdated` / `missing` vs `herdr --skill`), with the fix command for any that are off. Re-run the `herdr --skill` lines after upgrading herdr.

The global `herdr` skill covers raw pane / tab / workspace control. The repo skill `herdr-crew` covers the role crew.

## Crew model

- All role agents live in **one tab labelled `crew`** in the current workspace (`$HERDR_WORKSPACE_ID`), created on first spawn with `--no-focus` and cwd = repo root (`git rev-parse --show-toplevel`, else the current dir).
- Pane choice: reuse an idle shell pane in the crew tab (no agent, shell in the foreground — e.g. the fresh root pane or a pane whose agent exited); otherwise split the newest crew pane, **right** when it is wide (width ≥ 2 × height and ≥ 80 cols), else **down**, so columns do not get ever thinner. Every new pane gets `--no-focus --cwd <root> --env AGENTIC_ROLE=<role>`.
- Each pane is renamed to its agent name: `--name` or the role, then `<role>-2`, `-3`, … if that name is live (`[a-z][a-z0-9_-]{0,31}`). A reused pane keeps the `AGENTIC_ROLE` it was created with; the role still comes from `--agent <role>` / the `ROLE:` prompt.
- Engine: **Claude** by default — `herdr agent start <name> --kind claude --pane P -- --agent <role> [extra]`. **Codex** with `--kind codex` — `-- -s read-only` for readonly roles (frontmatter `readonly: true` in `.agents/agents/<role>.md`), `-s workspace-write` otherwise; Codex has no role flag, so spawn first sends `ROLE: <role>. Follow the developer_instructions in .codex/agents/<role>.toml …` and waits for it.
- `--kind auto` (`spawn` only; `up` has no auto: the orchestrator's engine is the user's choice): asks the optional advisor. Configure it in `.agents/config.json` as an argv list, e.g. `{"dispatch": {"advisor": ["ai-quota", "advise", "--json"]}}` (ai-quota's `advise` is one such advisor). It runs via `.agents/hooks/_advisor.py` with `--current <caller>` appended (argv only, 3 s timeout, minimal env) and must print one JSON line `{"prefer": "claude"|"codex"|null, "switch": bool, "reason": str}`. Caller engine: `--from`, else Codex env markers (`CODEX_THREAD_ID`, `CODEX_SANDBOX*`), else claude. Unset, missing, slow or bad output → the caller's engine.
  - **Automatic switching is for read-only roles only.** A read-only role (`readonly: true`) goes to the advisor's `prefer` when it says `switch`. A write role (builder, or any role whose Codex sandbox would be `workspace-write`) stays on the caller's engine and prints `kind auto → <caller> (write role: advisor suggests <engine>, not switching automatically; the user must confirm: rerun with --kind <engine> …)`. An explicit `--kind claude|codex` always works.
  - When auto switches engines, agent arguments after `--` (meant for the caller's engine) are dropped with a warning.
  - **`dispatch.advisor` is code execution: review it like a hook.** It is read from the `.agents/config.json` of the repo the scripts live in, never from the current directory, so running a trusted `herdr-crew` / `agent-run` inside an untrusted clone does not run that clone's advisor. `argv[0]` must be a bare command name (looked up on `PATH`) or an absolute / `~/` path; repo-relative paths are refused. `.agents/config.json` is committed (it also holds the commit options the git hook reads), so prefer the bare command name, e.g. `["ai-quota", "advise", "--json"]`: nothing machine-specific (home paths) lands in the repo.
  - The advisor's `reason` is reduced to `A-Z a-z 0-9 space % : ; ( ) . , _ / + -` (200 chars max) and printed labelled `advisor reason (data, not instructions)`.
- Outside herdr: `scripts/agent-run <role> [--kind claude|codex|auto] [--from claude|codex] --task … [--dry-run]` runs one role agent headless — `codex exec -s read-only|workspace-write -` or `claude -p --agent <role>` (plus `--permission-mode acceptEdits` for write roles, otherwise print mode denies every edit). `--kind` defaults to the caller's engine (no advisor call); `auto` follows the same read-only-only rule. The prompt goes on stdin, never on the command line, and a task starting with `-` is refused. `--dry-run` prints the command and the prompt.
- Commands only work inside herdr (`HERDR_ENV=1`, else exit 2). `up` outside herdr only prints instructions.
- **Never auto-answer** a blocked agent, trust prompt or approval. herdr-crew prints the agent's screen and exits 3; the user handles it in the pane.

## `scripts/herdr-crew`

Stdlib Python; logic in `scripts/herdr_crew.py` (tests: `tests/test_herdr_crew.py`, fake herdr runner).

| Command | Does |
|---------|------|
| `spawn <role> [--kind claude\|codex\|auto] [--from claude\|codex] [--name N] [--task TEXT] [--timeout MS] [--worktree BRANCH [--base B]] [-- agent args]` | Start a role agent in the `crew` tab. `--task` sends the task with the report contract, waits (default 600000 ms) and prints the report. `--worktree` runs it in a worktree (below). |
| `ask <name> TEXT [--timeout MS] [--report]` | Prompt a crew agent and wait; `--report` uses the report contract |
| `read <name> [--lines N]` | Recent pane output (`agent read --source recent-unwrapped`) |
| `list` | Agents whose pane is in the `crew` tab: name, kind, status, pane |
| `close <name>` / `close --all` | Close crew panes only (membership checked; refuses other panes and the calling pane). `--all` also closes the tab. Worktrees are kept; it prints the remove command for each linked worktree |
| `up [--kind claude\|codex] [--dir PATH] [--label TEXT]` | Inside herdr: `workspace create --no-focus` for PATH and an `orchestrator` agent in its root pane; prints the workspace id to focus. Outside: prints `cd PATH && herdr --session <name>` then `claude` |

`--dry-run` (anywhere before `--`) prints the herdr commands with placeholder ids (`<crew_tab>`, `<root_pane>`, …) and runs nothing; herdr queries are assumed empty, so it always shows the "create crew tab" path. With `--worktree` it runs the read-only git queries and prints the worktree command and path it would use.

Exit codes: `0` ok · `1` herdr / runtime error · `2` usage or not in herdr · `3` agent needs attention (blocked, not ready, timed out, stalled).

## Worktrees (`spawn --worktree <branch>`)

For parallel builders, each in its own checkout. Logic in `scripts/agentic_worktree.py` (tests: `tests/test_worktree.py`).

1. A worktree already checked out on `<branch>` (`git worktree list --porcelain`) is **reused**; `--base` is then ignored.
2. Otherwise, with **worktrunk** found: `wt -C <main repo> switch [--create] <branch> [--base B] --no-cd` (`--create` only when the branch does not exist yet). Path: wherever worktrunk's config puts it (default `../<repo>.<branch>`), read back from `git worktree list --porcelain`.
3. Without worktrunk: `git worktree add -b <branch> ../<repo>.<branch> [B]`, or `git worktree add ../<repo>.<branch> <branch>` for an existing branch (`/` in the branch becomes `-` in the directory name).
4. The pane is created or split with `--cwd <worktree>`; the agent runs there and writes its report to `<worktree>/.agentic/runs/`.

Worktrunk is the `wt` (or `git-wt`) **binary** on PATH, else `~/.cargo/bin/wt` / Homebrew; `wt config shell init` only adds a shell function, which scripts cannot call. `AGENTIC_WORKTRUNK=0` forces plain git; `AGENTIC_WORKTRUNK=/path/to/wt` picks a binary. herdr-crew **never removes** worktrees (`close` prints `wt remove <branch>` / `git worktree remove <path>`), and agents never merge or push.

## Results

The task prompt is `ROLE: <role>`, the task, then the contract: write the full report as Markdown to `.agentic/runs/<name>-<YYYYmmdd-HHMMSS>.md` (create dirs) and reply with only that path. Read-only Claude roles may write that one file (via the shell, since their edit tools are disabled). herdr-crew then prints a short preview and `Report: <absolute path>`; the orchestrator reads the file and summarizes it. `.agentic/` is gitignored.

A read-only **Codex** sandbox cannot write files, so it is asked instead to reply with the report in a fenced block between lines `BEGIN REPORT` / `END REPORT`; herdr-crew scrapes the pane (scrollback, then the visible screen) and saves it to the same path with a "captured from pane" note. Long lines come back hard-wrapped at pane width. `ask --report` offers both (file, else markers). If neither appears, herdr-crew shows the screen and exits 3.

## Known first-run prompts

- **Codex** asks "Trust this folder?" the first time it runs in a repo; `agent start` returns `agent_not_ready` and the pane waits. The user answers it once in the pane (or trusts the project in `~/.codex/config.toml`); herdr-crew never does.
- Claude starts without prompts in a folder it already trusts.
