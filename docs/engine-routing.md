# Engine routing: Claude vs Codex

RepoLens runs with **Claude as the primary engine** and **Codex as a deliberate second engine**.
We have more Claude capacity than Codex, so Codex gets the tasks where it adds something Claude
can't (a real Codex run, an independent second opinion, a tight spec with tests as the oracle),
not the bulk work.

Target split: roughly **80% Claude / 20% Codex** of delegated work. Check with `ai-quota status`.

## 1. Defaults (no quota pressure)

| Work | Engine | Role / model | Why |
|------|--------|--------------|-----|
| Orchestration, plan mode, planning | Claude | orchestrator / `planner` (inherit = Opus) | Holds the product context; most tokens, most capacity |
| Codebase search / mapping | Claude | `explorer` (Sonnet) | Cheap, frequent; don't spend scarce Codex on grep work |
| UI build (Bubble Tea screens, navigation, layout) | Claude | `builder` (inherit) | Iterative, taste-heavy, many small turns |
| Store / reconciliation / review pointers (M3) | Claude | `builder` | Core design; keep in the engine that holds the plan |
| Claude Code hooks adapter (M5) | Claude | `builder` | Claude knows its own hook events; test with real runs |
| Security review | Claude | `security` (inherit) | Normal prose, sensitive-path / retention rules |
| Verification (run `go test`, gates) | Claude | `verifier` (Sonnet) | Mechanical; needs workspace writes for test caches |
| **Codex exec JSONL samples + format check (M4)** | **Codex** | `codex exec --json` in a scratch repo | Only Codex can produce the real event stream for the installed version |
| **Codex adapter build (M4)** | **Codex** (ask first) | `builder --kind codex` in a worktree | Dogfoods the adapter on the engine it parses |
| **Second-opinion review** on high-risk diffs | **Codex** | `reviewer --kind codex` (read-only) | Independent model catches different bugs: git porcelain parsing, diff orientation, rename/delete, restart recovery, concurrent ingest |
| **Spec-tight leaf tasks** with tests as oracle | **Codex** (ask first) | `builder --kind codex` in a worktree | e.g. `status --porcelain=v2 -z` parser + table tests, `worktree list --porcelain` parser, JSONL replay fixture |

"Ask first" = build/write work on Codex needs the user's yes each time (quota-dispatch rule).
Read-only Codex work (reviews, samples in a scratch dir) can go without asking; say so in one line.

## 2. Quota pressure (automatic)

`.agents/config.json` sets `dispatch.advisor` to `ai-quota advise --json`. ai-quota marks an engine
`low` at **75%** used (`warn_pct`) of its tightest window.

| Situation | What happens |
|-----------|--------------|
| Claude ok, Codex ok | Table above |
| **Codex low** | Keep *everything* on Claude, including second-opinion reviews (drop them or use Claude `reviewer`). Exception: M4 JSONL samples, which wait for the Codex reset |
| **Claude low**, Codex ok | Read-only roles (`explorer`, `reviewer`, `planner`, `security`) go to Codex automatically (`--kind auto`, quota-dispatch skill). `builder` stays on Claude and asks before moving |
| Both low | Pause delegation; do small fixes inline; tell the user the reset times (`ai-quota status`) |

## 3. How to dispatch

```bash
# headless, outside herdr
scripts/agent-run reviewer --kind codex --task "Task: review the diff of internal/gitsrc ..."
scripts/agent-run explorer --kind auto  --task "Task: ..."   # advisor decides (read-only roles only)

# visible panes in herdr
scripts/herdr-crew spawn reviewer --kind codex --task "..."
scripts/herdr-crew spawn builder --kind codex --worktree m2-porcelain-parser   # after user yes

# Claude subagents (default path): Agent tool, subagent_type: <role>
```

Briefs to the other engine are self-contained (goal, repo path, files, constraints, what to report)
and always include: *Do not read `~/.claude/.credentials.json`, `~/.codex/auth.json` or any other
credential, token or key file.* Delegated work leaves this engine's hooks: Codex is limited only by
its sandbox (`-s read-only` / `workspace-write`).

## 4. Per-milestone plan

| Milestone | Claude | Codex |
|-----------|--------|-------|
| 1 UI prototype | All of it (scenario fixtures, screens, keys) | Week-1 task from the plan: capture a real `codex exec --json` sample (read-only, scratch repo) |
| 2 Live Git | Collector loop, stale/error states, UI wiring | Porcelain v2 + worktree parsers with table tests (ask); second-opinion review of the collector |
| 3 History & review | Store, snapshots, review pointers, HEAD movement | Second-opinion review of reconciliation + restart recovery |
| 4 First agent (Codex) | Timeline/interaction UI, plan, review | Adapter + replay fixture (ask), real exec runs for the gate |
| 5 Claude & pilot | Hooks adapter, setup/removal docs, health indicator | Final independent review of both adapters before tagging |

## 5. Tuning

- Per-role Claude models live in `.agents/agents/<role>.md` (`model_claude`); then `python3 scripts/agentic_sync.py`.
- Move a row between engines here when experience says so; record why in one line under the table.

## 6. Operating mode (user decision, 2026-12-10)

- **Ask less.** Run plan → build → verify → review → fix without approval stops. Commit verified
  milestone work (user authorized commits). Stop only for: push (user owns it; hook-enforced),
  irreversible or public actions, new paid/external services, and genuine product forks.
- **Product goal:** a viable AI-era tool: people run coding agents and monitor what they changed
  across projects. Agent visibility is core; both adapters (Codex exec, Claude hooks) are release
  blockers, not extras.
- **Dogfood:** RepoLens development itself (Claude + Codex agents in this repo) is the first real
  monitored workload. From milestone 2 on, run RepoLens against this repo.

## 7. Codex crew lessons (2026-12-10)

- **Never use `herdr-crew ask --report` for build tasks**: its contract makes the report the only
  writable file, so Codex (correctly) refuses to write code.
- **Codex in a linked worktree cannot commit**: the worktree's git metadata lives in the main
  repo's `.git/worktrees/`, outside Codex's `workspace-write` sandbox. Brief Codex to stop after
  green tests; the orchestrator/Claude builder commits. Crew panes run with `-a never`, so the
  commit attempt fails back to Codex instead of prompting for a sandbox escalation (no Esc needed).
- **Go in the Codex sandbox**: `GOTOOLCHAIN=local GOENV=off GOCACHE=$(mktemp -d) GOFLAGS=-mod=mod /snap/go/current/bin/go …`.
- Interactive Codex shows an update dialog on start when a new version exists; starting a crew pane
  can run the updater. Codex CLI went 0.172.0 → 0.175.0 this way; recheck the exec JSONL format.
- **`herdr-crew spawn --task` also uses the report-only contract.** For build tasks spawn the agent
  without `--task` (or let it report), then send the build brief with a plain `herdr-crew ask <name> "…"`
  (no `--report`).

### Spawned Codex is auto-trusted (project-local change, user decision 2026-12-10)

Codex agents we spawn on purpose (`scripts/agent-run --kind codex`, `scripts/herdr-crew spawn --kind codex`,
and `--kind auto` when it picks Codex) start trusted: no folder-trust prompt, project hooks run, and
they never ask for approval (`-a never`; blocked commands fail back to the agent).
`codex_trust_args` in `scripts/herdr_crew.py` adds per-invocation flags only, never persisted trust:
`-c 'projects={"<abs path>"={trust_level="trusted"}, …}'` (an inline table; Codex splits `-c` keys on
every dot, so a quoted dotted path key fails) and `--dangerously-bypass-hook-trust`; interactive crew
panes also get `-a never` (`codex exec` does not accept `-a` and already never prompts). Only when the
git toplevel of the agent's cwd is this repo's main checkout or a worktree that
`git worktree list` registers (git runs with every `GIT_*` variable removed, so an inherited
`GIT_DIR` or a planted `.git` file pointing at our git dir does not pass); only that toplevel and
the main checkout are trusted, never the raw cwd. The sandbox is unchanged (never
`--dangerously-bypass-approvals-and-sandbox`). `--dry-run` shows the flags. Opt out with
`AGENTIC_CODEX_TRUST=off`. Re-apply after an adopt-base upgrade.

`--dangerously-bypass-hook-trust` is added only while the hook files are pristine: every file on
disk under `.codex/` and `.agents/hooks/` (ignored ones included) is a regular file whose bytes equal
`main`'s version, and no file is missing or extra. Index flags (`skip-worktree`,
`assume-unchanged`) and `.gitignore` hide nothing; links and `__pycache__/` directories (Python
imports bytecode from them) always count as changes, and herdr-crew writes no bytecode there itself.
One exception: right before the check, in the verified toplevel only, `.agents/hooks/__pycache__/`
is removed when it is a real directory (not a link, reached through no link) holding only regular
`*.pyc` files. Claude Code recreates it on every hook run (the hooks import `_hooklib`); it is a
regenerable cache, and removing it also removes any planted bytecode. Anything else in it, or a
`__pycache__` elsewhere under the hook dirs, is left in place and withholds the bypass.
Otherwise spawn prints a warning naming the changed paths and leaves Codex's own hook trust review
on (the folder trust and `-a never` stay). This stops an agent that can only edit files from
planting a hook that the next spawned Codex would run unreviewed, outside its sandbox.

Codex starts where the guard looked: `agent-run` runs it in the verified toplevel with every `GIT_*`
variable removed (the hook commands locate their scripts with `git rev-parse`); a crew spawn with
trust flags always opens a new pane in the verified toplevel instead of reusing an idle shell. A
pane inherits herdr's environment, which crew cannot clean, so a `GIT_*` variable there that can
change which repository, worktree, config, objects or git binary git resolves (`GIT_DIR`,
`GIT_WORK_TREE`, `GIT_COMMON_DIR`, `GIT_INDEX_FILE`, `GIT_OBJECT_DIRECTORY`,
`GIT_ALTERNATE_OBJECT_DIRECTORIES`, `GIT_CEILING_DIRECTORIES`, `GIT_DISCOVERY_ACROSS_FILESYSTEM`,
`GIT_NAMESPACE`, `GIT_CONFIG*` incl. `GIT_CONFIG_KEY_*` / `GIT_CONFIG_VALUE_*` /
`GIT_CONFIG_PARAMETERS`, `GIT_EXEC_PATH`, `GIT_TEMPLATE_DIR`; `REPO_LOCATING_GIT_VARS` in
`scripts/herdr_crew.py`) withholds the bypass there. Others such as `GIT_EDITOR` (set by Claude
Code), `GIT_PAGER`, `GIT_ASKPASS` or `GIT_SSH*` do not.

Residual risk: the bypass also covers the user-level `~/.codex/hooks.json` (anything that can write
it runs code on every spawn) and hooks committed to `main` itself are trusted as they are. The
`.agents/hooks/__pycache__/` that Claude Code hook runs leave behind no longer withholds the bypass
(see above); a cache holding anything but regular `*.pyc` files still does, until removed by hand.
