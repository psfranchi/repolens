# RepoLens v0.1.0

First public release. RepoLens is a local-first terminal monitor for Git repositories, worktrees
and coding-agent activity: leave it in a pane while Claude Code or Codex work, and see which
checkout changed, which files and versions, which agent turn reported each change (and which
changes nobody reported), the exact hunk, and whether it was committed. Everything stays on your
machine: RepoLens makes no network calls of its own and runs git with lazy object fetching off
(`GIT_NO_LAZY_FETCH=1`, effective with git 2.44 or newer; older git can still fetch a missing
object of a partial clone). See [Security](https://github.com/psfranchi/repolens#security).

## Features

**Overview and timeline (M1).** One screen of projects and worktrees with text labels
(`[2 modified]`, `[unseen commit]`, `[active]`), a per-worktree timeline of saves, stages,
commits and agent turns, diffs that open on the exact hunk, follow/pause/catch-up while events
arrive, filters (all / files / commits / agent work). Every screen works at 80 columns and in a
narrow pane.

**Live Git (M2).** `repolens add <path>` registers checkouts; their linked worktrees are
followed. Status comes from git's machine-readable output (`status --porcelain=v2`,
`worktree list --porcelain`). Filesystem events (inotify) wake a checkout within about 0.2 s;
it falls back to polling, labelled, when inotify is unavailable or its limit is reached. A
monitored checkout's own git config is untrusted: the filters, diff drivers, fsmonitor and pagers
it defines are neutralised before every git call, except for a window of a few milliseconds
between that check and the call, which a sandboxed agent rewriting `.git/config` could race
(see [Security](https://github.com/psfranchi/repolens#security) for the race and the
mitigation). `repolens <path>...` watches unregistered checkouts while it runs; they are
monitored (snapshots and agent events) like registered ones for that session.

**History and review (M3).** A local SQLite history of observations, file versions (`v1`, `v2`,
...) with bounded content snapshots, commits and review marks. Old diffs stay as they were
(frozen); `r` marks a version reviewed and newer ones stay unread; branch switches, amends,
rewrites and resets are labelled; time RepoLens was not running is marked as a gap. Retention
(30 days by default), `repolens purge`, `repolens remove --purge`. Files whose name matches the
snapshot exclusions are not snapshotted: filename patterns (defaults include `.env`, `.env.*`,
`*.pem`, `*.key`, `id_rsa*`, `*credentials*`, `*secret*.json`, `.ssh/`, `.aws/`; full list in
the [README](https://github.com/psfranchi/repolens#privacy)), configurable with `snapshots.exclude` and
`snapshots.exclude_defaults`. A secret in an ordinarily named file is snapshotted.

**Agents (M4–M5).** `repolens hooks install --client claude|codex` adds RepoLens to Claude Code
and Codex hook configs (your own entries are kept; a backup is written). Hooks spool events in
about 2 ms and never fail the agent; the monitor records them. The timeline shows agent turns
with their tools and subagents, and tags each change `(reported·claude)`,
`(during claude)` or `(observed)`. The turn screen lists the files the agent reported, what else
changed during the turn, and the tools it ran; `i` on a change jumps to its turn. Scripted
`codex exec --json` runs can be piped through `repolens ingest --client codex-exec --tee`.
`repolens hooks status` reports installation, Codex trust, spool backlog, drops and the last
event per client.

**Release prep (this release).** `repolens --version` / `repolens version`, static Linux
binaries with checksums.

## Install

Download `repolens_v0.1.0_linux_amd64` (or `repolens_v0.1.0_linux_arm64` on `aarch64`) and
`SHA256SUMS`, then:

```bash
sha256sum --check --ignore-missing SHA256SUMS
install -D -m 0755 repolens_v0.1.0_linux_amd64 ~/.local/bin/repolens   # arm64: repolens_v0.1.0_linux_arm64
repolens --version
```

The installed name must be `repolens`, or a symlink named `repolens` pointing at the versioned
file. `~/.local/bin` must be on your `PATH` (`export PATH="$HOME/.local/bin:$PATH"` in your
shell profile).

From source (Go 1.27.4 or newer, per `go.mod`):
`go install github.com/psfranchi/repolens/cmd/repolens@latest`.

Then: `repolens add .` in a checkout, and `repolens`.

## Hooks setup

```bash
repolens hooks install --client claude    # ~/.claude/settings.json (--project: .claude/settings.local.json)
repolens hooks install --client codex     # $CODEX_HOME/hooks.json or ~/.codex/hooks.json
repolens hooks status
```

**Codex:** new or changed hooks run only once trusted. Start Codex, run `/hooks` and trust the
RepoLens entries before relying on them (`codex exec` cannot ask). Removing RepoLens entries that
sit before other hooks can make Codex ask to trust those again; `hooks remove` warns when it
does.

Remove with `repolens hooks remove --client claude` / `--client codex`.

## Privacy

- Stored by default: what RepoLens observes in monitored checkouts (the ones you added, and those
  a running `repolens <path>...` session watches): file versions, bounded snapshots (except files
  matching the exclusion patterns), commits, review marks, and agent metadata (session and turn
  ids, tool names, status, timings, reported paths inside monitored checkouts, a short redacted
  summary per tool call).
- Never stored: agent file contents, edit strings, patch bodies, command output, reported paths
  outside monitored checkouts (judged by resolved path, so a symlink leading out counts as
  outside), events from checkouts that are not monitored.
- Opt-in per repository: prompt and response text (`repolens agent-text <path> on`; redacted,
  at most 4 KiB each).
- Redaction is best effort: common token shapes (distinctive ones such as `ghp_`, `sk-ant-` or
  `AKIA` keys also when glued to other text) and secret-looking assignments are masked, an
  unusual shape can slip through. Avoid secrets on command lines.
- Purge any time: `repolens purge --all | --older-than D | --repo X` (dry run without `--yes`).
  `--all` also deletes agent events still queued in the spool and its quarantine; `--older-than`
  and `--repo` cover the database only.

## Known limits

- **Event times are receipt times.** Neither client puts timestamps in hook payloads; RepoLens
  timestamps an event when the hook runs (Claude hooks are asynchronous, so a few ms late).
- **Shell deletions are not "reported".** A file an agent removes with `rm` in a shell command
  is not reported by the client; RepoLens shows it as changed *during* the turn (observed), not
  reported. The same holds for any change made by a shell command.
- **Offline gaps.** While RepoLens is not running nothing is observed: intermediate versions
  are lost, a file created and deleted meanwhile never appears, and what changed shows up at the
  time RepoLens found it after restart, above the "not running" marker. Gaps shorter than a
  minute are not marked.
- **Rapid saves collapse.** Saves within one burst (about a second) become one version.
- **Linux-only release binaries.** macOS and Windows build from source but are untested; file
  watching is Linux-only (other systems poll every `--interval`). On Windows the agent spool is
  not locked: appends rely on single writes, and draining can race a concurrent append, so an
  event can be lost.
- **Interactive Claude interrupts** (Esc during a turn) are handled from the documented hook
  shape only; no real capture was available. Report a turn that stays "running".
- **The hook binary must be named `repolens`** (or be run through a symlink named `repolens`).
  `hooks install` refuses another name, because entries pointing at it would not be recognised
  later by `status` or `remove`.
- **Partial clones on git older than 2.44** can fetch a missing object from their promisor
  remote when RepoLens reads it: `GIT_NO_LAZY_FETCH` needs git 2.44.
- One monitor per history database; use `--db` for a separate one.
