# Repository monitor — research and execution plan
10 December 2026 • Free, local-first • Proposed first platform: Ubuntu

## Product decision
Design the review screen first. Implement Git as the first data source. Add agent context to the same screen once the core workflow is readable. The first audience is a developer returning to one or more active projects who needs to know where to look, what changed and what reached a commit. No subscription or AI inference is needed for monitoring.

## What the research supports
| Evidence | Design consequence |
|---|---|
| [GitDirector](https://github.com/anitoanto/gitdirector) already combines multi-repo status, terminals and agent sessions. [Biomelab](https://biomelab.dev/) offers a desktop worktree dashboard. | Benchmark time to inspect a meaningful change. Repository counts and pane counts are weak differentiators. |
| [Agent Change Review](https://marketplace.visualstudio.com/items?itemName=myopaingthu.agent-change-review) supports per-request Claude review across repositories and documents limitations for shell edits and simultaneous sessions. [Claude-Code-Diff-Review](https://github.com/Gorluxor/Claude-Code-Diff-Review) supports round-based review. | Test the narrower hypothesis that a single review queue covering manual edits, shell commands and multiple agents saves effort. |
| [Git status](https://git-scm.com/docs/git-status) distinguishes index, working tree and untracked files. [Git worktree](https://git-scm.com/docs/git-worktree) documents machine-readable worktree discovery. | Key history by checkout, preserve staged and unstaged states independently, and show the comparison behind a diff. |
| [Codex non-interactive mode](https://developers.openai.com/codex/noninteractive/) emits structured JSON Lines. [Claude Code hooks](https://code.claude.com/docs/en/hooks) expose session events. | Build opt-in adapters. Filesystem observations can stand alone when no agent integration is active. |

Evidence comes from published descriptions and documentation. Adoption, comparative usability and performance need hands-on validation. Recheck provider event formats against installed versions before implementing.

## Interface specification
Start with a responsive terminal layout that works in a tmux pane without requiring tmux. At full width show a small project/worktree list on the left and grouped activity on the right. In a narrow pane, use a single list and drill-down. Enter opens a full-width detail screen; Escape returns to the same selection and scroll position. Prioritize the following states:

1. **Overview.** Each project row shows worktree/branch, count of changed files awaiting review, last meaningful activity and elapsed time. A clean checkout may still have an unseen commit. Keep a stable project order; use text labels alongside color.
2. **Timeline.** Group bursts of saves into one expandable change. Show time, event type, affected files and source when known. Commit entries show subject and short SHA. Start with filters for worktree, files, commits and agent interactions. Provide follow-live and paused modes. While reading, new events increment a counter instead of moving the cursor.
3. **Diff.** The heading names both versions, for example “Reviewed version → observed at 14:12” or “Index → working tree.” Show changed hunks first. Provide next/previous file, context expansion and mark-reviewed. For binary or oversized files show path, size and why the preview is unavailable.
4. **Commit detail.** Open a commit to see author, subject, changed paths and per-file patch. Label the parent comparison for merges. Let the reader return to the worktree timeline in one action.
5. **Interaction detail.** Later, show tool, session, event type, optional prompt/response and related observations. Distinguish a provider-reported file operation from other files changed during the same time window.

### Example user journey
A developer opens API and web worktrees. Web had a dirty file at startup. While the developer inspects an API diff, an agent commits a web change and edits the API file a second time. The current diff stays still. On return, the overview shows a new web commit and a newer API version. The existing dirty web file is labeled as present at startup. Opening the commit reveals its actual patch. Marking the first API version reviewed leaves the newer one unread.

## Backlog and acceptance gates
Planning estimate for one developer working 6–8 hours per week. Use the gates to decide when to advance; weeks are estimates.

| Milestone | Deliverable and implementation tasks | Gate |
|---|---|---|
| 1 • Week 1 • UI prototype | Build a navigable prototype using fixed data for the journey above. Include an idle project, an unseen commit, rapid saves, a long path and a narrow terminal. Compare with the participant’s existing workflow. | Ask five developers to identify the active project, open the relevant hunk and tell whether it was committed. Proposed target: four of five complete all three unassisted within one minute. Fix misleading labels before adding collectors. |
| 2 • Week 2 • Live Git | Register local repos; enumerate worktrees; capture branch, HEAD, staged/unstaged status and nonignored untracked files. Use Git CLI with machine-readable output. Start with polling and measure it; add debounced filesystem wakeups if needed. Show stale/error states per checkout. | Run two repos and a linked worktree. Edit, stage, partially stage, commit, delete and switch branches. Display matches Git and refresh preserves selection. Include an empty repo and detached HEAD. |
| 3 • Weeks 3–4 • History and review | Persist observations, checkpoints, file versions and review pointers locally. Record initial dirty state separately. Browse recent Git commits immediately on enrollment. Store bounded snapshots for observed text edits. Implement paused diffs, deletion previews and version-specific review. Detect HEAD movement and enumerate new commits where ancestry permits; label a branch switch or rewrite separately. | Restart and reopen an older diff; review a version while a newer one arrives; make two commits between refreshes; inspect a commit with a clean working tree. Old diffs remain stable. Mark offline gaps explicitly. |
| 4 • Week 5 • First agent | Validate a real sample in week 1, then implement Codex exec JSONL ingestion. Capture session and turn boundaries, reported messages/operations and failure states. Add the prompt only when explicitly supplied by the invoking workflow. Provide a small JSONL replay fixture for development. | In one run, navigate from a reported interaction to the worktree timeline and its diffs. Concurrent manual edits remain labeled as observed. Malformed, duplicate and unknown events leave Git monitoring usable. |
| 5 • Week 6 • Claude and pilot | Add opt-in Claude Code hooks for prompt, tool result and stop. Supply example setup and removal instructions, plus an adapter health indicator. Pilot on Ubuntu in normal terminals and tmux. | Test an actual run of each adapter, a run with hooks disabled and two sessions sharing a checkout. Publish a free tagged release once the UI gate and data integrity tests pass. |

If time is tight, ship milestone 3 as a Git-only preview. The full planned release includes both agent adapters. If initial testers mainly use interactive Codex, investigate its supported integration interfaces before committing to an interactive adapter. The exec integration covers scripted runs.

## Implementation notes
- Suggested stack: Go, Bubble Tea, native Git CLI and SQLite. Keep UI navigation independent from capture so the same prototype scenarios can drive UI tests. A single local process suffices initially; incoming agent events can be written via a small ingest subcommand.
- Suggested entities: project; worktree; observation (ID, timestamp, source, checkout, type, summary); file version (path, prior version, digest, content reference); commit (object ID, parents); session/turn (provider IDs); review pointer (worktree, path, viewed version). Preserve observation time and provider time separately.
- A watch notification triggers reconciliation. Git state is authoritative for staging and commits. A filesystem snapshot is authoritative only for the bytes observed. Serialize reconciliation per checkout and record announced versions transactionally with their content. A periodic rescan recovers current state after missed notifications; intermediate saves may be irrecoverable.
- Use local bounded storage outside monitored repositories. Default agent logging to event metadata; make prompt/response text opt-in per project. Respect ignore rules, exclude configured sensitive paths from snapshots, and expose retention and purge. Git commits can already contain sensitive material; avoid copying whole repos or raw transcripts into the database.
- Validate diff orientation, rename/delete handling, existing dirty files, rapidly rewritten files, binary handling, concurrent ingestion and restart recovery. Reserve expensive diff generation for selected details. Measure refresh delay and idle CPU on a real repo before choosing watcher complexity.
- Proposed release targets: ordinary changes visible within two seconds on the developer’s representative checkout; no selection jumps while reading; a stable frozen diff after restart within retention; graceful rendering at 80 columns. Record tested hardware, repo size and detection limits.

### M2 measurements (2026-12-10, polling at `--interval 1s`)
- Hardware: Intel Core i7-9700K (8 cores, 3.6 GHz), 30 GiB RAM, Linux 7.0.0, git 2.53.0, go 1.27.4. Each repolens ran in a detached tmux session (120×35).
- Repos: this repo (168 tracked files, dogfood), `lat-small` (throwaway, 1 file), `lat-large` (throwaway, 20,000 files in 200 directories).
- Edit→visible latency: a new file is written, then `tmux capture-pane` is polled every 10 ms until its name appears on the timeline; random 1.000–1.999 s pause between trials so writes do not lock to the poll phase. 10 trials each, sorted (ms):
  - lat-small: 237 333 334 387 428 632 646 797 936 989 — max/p95 ≈ 1.0 s
  - lat-large: 74 143 170 210 292 416 578 593 662 906 — max/p95 ≈ 0.9 s
  - Target (≤ 2 s p95) met on both. Expected bound: one interval plus one status run plus a frame.
- Idle CPU over 60 s (no edits; `/proc/<pid>/stat` utime+stime for repolens, cutime+cstime for its reaped git children; `ps -o %cpu` lifetime average was 0.2 % for all three):
  - this repo: repolens 0.25 %, git 0.20 % (one core)
  - lat-small: repolens 0.28 %, git 0.13 %
  - lat-large: repolens 0.31 %, git 5.30 %. The cost is `git status --untracked-files=all` itself: about 50 ms CPU per poll for 20k files.
- Detection limits: polling only. Writes inside one interval collapse into one version, and a file rewritten with the same size and mtime is missed. `--untracked-files=all` over large non-ignored directories can hit the 5 s poll timeout. The checkout then shows `[error: timed out] [stale]`.
- Conclusion: latency is well inside the target. Idle CPU stays under 1 % on small and medium checkouts, but not on a 20k-file checkout (≈ 5.6 % of one core). The plan's `≪ 1 %` target is missed there. Filesystem wakeups (fsnotify), or `core.untrackedCache`/fsmonitor with a slower idle rescan, need a separate plan.

### M3 measurements (2026-12-10, fsnotify wakeups, default `watch.*` config)
- Same hardware, tools and method as M2 (detached tmux 120×35, `--db` in a temp dir, `repolens <path>` so polls are recorded). Repos: this repo (dogfood), `lat-large` (20,000 files in 200 directories).
- Edit→visible latency, 10 trials each, sorted (ms):
  - this repo: 158 169 169 169 170 170 170 171 171 172 — p95 ≈ 0.17 s
  - lat-large: 169 169 169 170 170 170 171 171 171 172 — p95 ≈ 0.17 s
  - Expected: the 150 ms debounce plus one status run and a frame (no dependence on the poll phase any more).
- Idle CPU over 60 s (one core; repolens itself, then its reaped git children):
  - this repo: repolens 0.32 %, git 0.10 %
  - lat-large: repolens 0.25 %, git 0.18 % (was 0.31 % + 5.30 % with 1 s polling). Git now runs at the 30 s safety rescan (status, ignored-dir status, config) and the 5 s worktree list.
  - 20k files: 0.43 % of one core in total, under the ≪ 1 % target. repolens's own share is unchanged from M2 (0.25–0.31 %), so it does not come from git work.
- Fallback checked by hand: `watch.max_watches: 2` on lat-large shows `[polling: inotify limit]` and still picks up an edit within one `--interval`.
- Detection limits: directories git ignores are not watched (their files are not shown anyway). Saves within one burst collapse into one version (a burst is polled at most 1 s after its first event). Files written into a new directory before its watch exists are picked up by the poll that follows the burst; anything else missed (event overflow, a ref written outside the git dir and `logs/`, such as `git branch -f` of another branch) shows at the 30 s rescan. The polling fallback is sticky until restart.

## First evening checklist
1. Sketch overview, timeline and diff using the example journey. Put realistic filenames and a commit in the mock data.
2. Bind Enter, Escape, next/previous and follow/pause. Ensure one-handed navigation works even with simultaneous updates.
3. Replay the same short scenario for a developer without explaining the layout. Ask “What happened while you were away? What would you open first? Has it been committed?”
4. Write down the first wrong turn and revise that screen. Only then wire Git into the interaction that proved useful.
