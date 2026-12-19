# RepoLens

Watch what your coding agents change, across all your repositories, from one terminal.

RepoLens is a local-first terminal monitor for Git repositories, worktrees and coding-agent
activity (Claude Code, Codex). Leave it running in a pane while agents work. Everything stays on
your machine: RepoLens makes no network calls of its own and stops git from fetching missing
objects lazily (see [Security](#security) for the limits).

**What you get**

- One overview of every registered checkout and worktree: what changed, what is staged,
  committed or not yet seen (`[2 modified]`, `[unseen commit]`, `[active]`).
- A timeline per worktree of saves, stages, commits and agent turns, with each change marked as
  reported by an agent, made during an agent turn without being reported, or seen by git only.
- The exact diff of every change, frozen at the version RepoLens saw (`v1`, `v2`, ...), and
  whether it was committed.
- The agent turn behind a change: tools used, files reported, what else changed meanwhile.

## Install (1 minute)

Linux, amd64 or arm64 (detected below). Downloads the release binary and `SHA256SUMS`, checks
the checksum, and installs only if it matches:

```bash
VERSION=v0.1.7
ARCH=$(uname -m | sed 's/x86_64/amd64/;s/aarch64/arm64/')
BASE=https://github.com/psfranchi/repolens/releases/download/$VERSION
cd "$(mktemp -d)" &&
  curl -fsSLO "$BASE/repolens_${VERSION}_linux_${ARCH}" &&
  curl -fsSLO "$BASE/SHA256SUMS" &&
  sha256sum --check --ignore-missing SHA256SUMS &&
  install -D -m 0755 "repolens_${VERSION}_linux_${ARCH}" ~/.local/bin/repolens &&
  cd - >/dev/null
repolens --version    # repolens v0.1.7
```

If `repolens` is not found, add `export PATH="$HOME/.local/bin:$PATH"` to your shell profile.

> **The binary must be named `repolens`** (or be a symlink named `repolens`): the hook entries
> it writes into your agent configs are recognised by that name, so `hooks install` refuses any
> other. A symlink to a versioned file works too
> (`ln -s repolens_v0.1.7_linux_amd64 ~/.local/bin/repolens`); upgrades then only move the link.

From source instead (Go 1.27.4 or newer, as `go.mod` requires; `go install` names the binary
`repolens`; macOS and Windows build but are untested):

```bash
go install github.com/psfranchi/repolens/cmd/repolens@latest
```

## First run (3 steps)

1. **Register your repositories.** In each repository you want to watch (its linked worktrees
   come along):

   ```bash
   cd ~/src/myproject
   repolens add .
   ```

2. **Connect your agents** (once per machine):

   ```bash
   repolens hooks install --client claude    # ~/.claude/settings.json
   repolens hooks install --client codex     # $CODEX_HOME/hooks.json or ~/.codex/hooks.json
   ```

   **Codex only:** Codex runs new hooks only once you trust them. Start Codex, run `/hooks` and
   trust the RepoLens entries (do this before any scripted `codex exec` run; it cannot ask).

3. **Start the monitor** and leave it running in a pane (`q` quits, `?` shows the keys):

   ```bash
   repolens
   ```

**Check it works:** run any agent (Claude Code or Codex) in a registered repository and let it
finish a turn. `repolens hooks status` then shows a recent event for that client, and the
monitor's status bar shows the time since it, e.g. `agents: claude 5s` (`—` no event yet, `!`
dropped events or errors). If not, see [Troubleshooting](#troubleshooting).

## Upgrade

Run the [install block](#install-1-minute) again with the new `VERSION`. It overwrites
`~/.local/bin/repolens`; the hooks keep working because the path is unchanged. Quit the running
monitor and start it again. Your history is kept: on first start the database is backed up,
migrated, and integrity-checked; the backup (`repolens.db.bak-v*`, next to the database) is
deleted once the check passes and kept if it fails.

## Using it

In the overview, `enter` opens a worktree's timeline; `enter` on a change opens its diff, with
whether it is staged, committed or gone. If RepoLens was not running, the timeline says so
(`RepoLens was not running 14:02–15:40`), and what changed meanwhile is shown at the time it was
found.

- `repolens` with no repositories registered plays a demo.
- `repolens <path>...` watches paths now without registering them: while it runs, those
  checkouts (and the linked worktrees it finds) are monitored like registered ones.
- `repolens list` shows what is registered; `repolens remove <path|name>` stops monitoring
  (history is kept).

## More on agents

In the timeline, changes carry their source: `(reported·claude)` the agent reported the change,
`(during claude)` it happened while a Claude turn ran but no agent reported it, `(observed)` git
only. Press `4` for agent work only, `enter` on an agent row for the turn (tools, reported files,
what else changed during it), `i` on a change for the turn it happened during.

- `repolens hooks status` covers both clients and both scopes: installed events, Codex trust (as
  far as it can be seen), spool backlog, drops and the last event per client.
- `--user` (default) edits your user config; `--project` edits the current checkout's own
  (`.claude/settings.local.json`, personal, keep it out of commits; or `.codex/hooks.json`).
  `--dry-run` shows the change without writing it.
- Scripted `codex exec` runs can also be piped in: `codex exec --json "..." | repolens ingest
  --client codex-exec --tee` (`--tee` passes the stream through).
- Hooks only queue events (about 2 ms per call, always exit 0); the running monitor records
  them. Events received while no monitor runs wait in the spool.
- Remove: `repolens hooks remove --client claude` (and `--client codex`). Only RepoLens's own
  entries are removed; the previous file is kept as `<file>.repolens.bak`.

## Keys

`↑↓`/`jk` move, `pgup`/`pgdn` (`ctrl+u`/`ctrl+d`) page, `g`/`home` newest row, `G`/`end` oldest
row, `tab` switch pane, `enter` open, `esc` back (to the row you had selected),
`space` expand, `1`–`4` timeline filters (all / files / commits / agent work), `i` agent turn of
a change, `f` newest row (from the projects pane: the newest new event in any worktree). On the
newest row the timeline is live (`● LIVE`) and follows new rows; on any other row your row never
moves and new rows above it show as `↑ N new · g newest`.
`n`/`p` next/previous file, `+`/`-` context, `r` mark reviewed, `v` newest version of the file,
`c` compare with the reviewed or prior version, `t` commit → timeline, `?` help, `q` quit.

Colours only speed scanning; text labels carry every meaning. Agent turns are violet, commits
and git operations that add or share history amber (`↑` push, `↓` pull), failures and git
operations that change commits or can lose work red (tagged `[rewrite]` / `[discard]`).
`NO_COLOR=1` renders plain text. The selected row of the focused pane is marked `»` (the
other pane's `▸`).

## Privacy

| | |
|---|---|
| **Stored** | File versions and diffs of the changes RepoLens observes in monitored checkouts (bounded snapshots; files whose name matches the snapshot exclusions are not snapshotted, see below), commits, review marks, and agent metadata: session and turn ids, tool names, status, timings, reported paths inside monitored checkouts, a short redacted summary per tool call and its git operation (subcommand from a fixed list, and class) |
| **Model name** | The model each agent session and turn ran on, when the agent says: Codex hooks name it on every event; for Claude, an interactive `SessionStart` names it, and at each `Stop` ingest reads the `model` field of the turn's last assistant message from the end of the session transcript (at most 256 KiB, nothing else of it kept). A name only (`claude-sonnet-4-5-…`, `gpt-5.2`, `qwen3:32b`), never prompts or responses |
| **Local model calls** | A tool call that ran a model on this machine (`ollama run\|chat\|generate`, a `curl`/`wget`/HTTPie request to Ollama's port 11434 on localhost, an Ollama MCP tool): the provider (`ollama`) and the model name when the command or tool input names it literally; the call's summary keeps only its shape and model (`ollama run qwen3:8b …`, `curl ollama /api/chat llama3.2 …`). Never the prompt, the request body or the URL |
| **Not stored** | Agent file contents, edit strings, patch bodies, command output, reported paths outside monitored checkouts, anything from checkouts that are not monitored |
| **Opt-in** | Prompt and response text, per repository: `repolens add --agent-text <path>` or `repolens agent-text <path> on` (redacted, at most 4 KiB each) |
| **Purge** | `repolens purge --older-than 30d`, `--repo <path\|name>` or `--all` (dry run unless `--yes`); `repolens remove --purge --yes <path>`. `--all` also deletes agent events still queued in the spool and its quarantine; `--older-than` and `--repo` cover the database only (queued events are stored at the next monitor start and can be purged then). History older than 30 days is pruned automatically |

**Shell directories** (`cd` / `pushd` targets, `git -C` directories, worktrees `git worktree add` creates) stay in the spool only inside a monitored checkout (a new worktree: when created from one), never other paths; the database stores none (they tie a session's turns to those checkouts).

*Monitored* checkouts are the ones you registered (`repolens add`, with their linked worktrees)
and, while a `repolens <path>...` session runs, the paths it watches and the worktrees it finds.

**Snapshot exclusions are filename patterns**, matched case-insensitively (a pattern without `/`
against the file name, one with `/` against the path inside the checkout), not a content scan. Defaults: `.env`, `.env.*`, `.envrc`, `*.pem`, `*.key`,
`*.p12`, `*.pfx`, `*.jks`, `*.keystore`, `*.kdbx`, `*.gpg`, `*.ovpn`, `id_rsa*`, `id_dsa*`,
`id_ecdsa*`, `id_ed25519*`, `.netrc`, `.npmrc`, `.pypirc`, `.pgpass`, `.htpasswd`, `kubeconfig`,
`*credentials*`, `*secret*.{json,yml,yaml,toml,env}`, `*.tfstate`, `*.tfstate.*`, `*.tfvars`,
`*.tfvars.json`, and anything under `secrets/`, `.secrets/`, `.ssh/`, `.aws/`, `.kube/`,
`.gnupg/` or `.docker/config.json`. Add patterns with `snapshots.exclude` in the config;
`snapshots.exclude_defaults: false` drops the defaults. A secret in a file with an ordinary name
is snapshotted like any other change.

Details in [Agent events: what is stored](#agent-events-what-is-stored) and [Security](#security).

## Data location

- Data: `$REPOLENS_DATA_DIR`, else `$XDG_DATA_HOME/repolens` (usually `~/.local/share/repolens`):
  `repolens.db`, the agent spool `spool/`, `roots.json`, `ingest.log`. `--db <file>` uses
  another database (its directory holds the rest).
- Config (optional): `$XDG_CONFIG_HOME/repolens/config.json`, else
  `~/.config/repolens/config.json`; never read from a monitored repository. Keys:
  `snapshots.{max_file_bytes,budget_bytes,exclude,exclude_defaults}`, `retention_days`,
  `backfill_commits`, `watch.{enabled,rescan,max_watches}`.

## Uninstall

```bash
repolens hooks remove --client claude
repolens hooks remove --client codex
repolens purge --all --include-registry --yes
rm -rf ~/.local/share/repolens ~/.config/repolens   # or your $REPOLENS_DATA_DIR / $XDG_* dirs
rm ~/.local/bin/repolens
```

## Troubleshooting

- **`[polling: inotify limit]`** on a checkout: it has more directories than the inotify watches
  RepoLens allows itself (a quarter of `fs.inotify.max_user_watches`), so it polls every
  `--interval` (default 1 s) instead. Raise the limit
  (`sudo sysctl fs.inotify.max_user_watches=524288`, persist it in `/etc/sysctl.d/`) and restart
  RepoLens. `[polling: watcher unavailable]` means inotify could not start at all.
- **No agent events** (`agents: claude —`): run `repolens hooks status`. It shows whether every
  event is installed, whether the hook binary still exists (`MISSING: reinstall the hooks` after
  moving it), the spool backlog and drops, and when each client last sent an event. For Codex,
  trust the entries with `/hooks`. Events come only from checkouts you added; others are
  dropped. Problems (never payloads) are logged to `ingest.log` in the data directory.
- **`already running (pid N)`**: one monitor per history database. Quit the other one, or use a
  different `--db`.
- **`[helpers disabled]`** on a checkout: see [Security](#security).

## Release

Maintainers: `scripts/release-build.sh vX.Y.Z` (clean tree required) builds the static Linux
binaries into `dist/` with the version stamped in (`-ldflags "-X main.version=vX.Y.Z"`), writes
`dist/SHA256SUMS`, and prints the `git tag` and `gh release create` commands. It does not run
them. Release notes live in `docs/release-notes-<version>.md`.

## Security

Live mode only reads: every git call uses `--no-optional-locks`, never a pager and never
prompts. RepoLens makes no network calls, and runs git with `GIT_NO_LAZY_FETCH=1`, so reading a
partial clone (`--filter=blob:none`) never fetches a missing object from its promisor remote:
the git call that needs it fails instead. That switch needs git 2.44 or newer: older git
ignores it and can fetch. A filter or diff driver a checkout defines could contact the network
if it ran; RepoLens neutralises them, except in the race described below. A monitored
checkout's own configuration (`.git/config`,
`config.worktree`, and every file they include, including `includeIf` files that only apply on
some branch or directory) is **untrusted**, because RepoLens is meant to watch
agent workspaces and cloned repositories, and git can run programs named there:

- always disabled: `core.fsmonitor` hooks, pagers (`--no-pager`, `GIT_PAGER=cat`),
  signature checks in `git log` (`log.showSignature=false`), external diff tools
  (`--no-ext-diff`, `GIT_EXTERNAL_DIFF` unset) and textconv (`--no-textconv`); `GIT_ASKPASS` and
  `SSH_ASKPASS` are unset;
- never inherited: repository and config overrides in RepoLens's own environment (`GIT_DIR`,
  `GIT_WORK_TREE`, `GIT_INDEX_FILE`, object and common directories, `GIT_NAMESPACE`,
  `GIT_CONFIG`, `GIT_CONFIG_PARAMETERS`, `GIT_CONFIG_COUNT`/`_KEY_*`/`_VALUE_*`), as when it is
  started from a git hook or an agent's shell;
- per checkout: before every scan and every diff RepoLens lists the config git would apply at
  that moment (`git config --list --show-scope`; listing runs nothing) and blanks every
  `filter.<name>.clean/smudge/process`, `diff.<name>.command/textconv`,
  `lfs.extension.<name>.clean/smudge` and `lfs.customtransfer.<name>.path` the checkout's own
  scopes define, for the calls that follow. Re-listing each time, rather than watching files,
  covers includes that become active on a branch switch, include targets created later and
  rewrites that keep a file's size and mtime; it costs one extra `git config` call (about 1 ms)
  per poll;
- git never runs inside a submodule, where configuration that was never read applies: dirty
  submodules are not inspected (`--ignore-submodules=dirty`) and a submodule change is shown as
  the commit ids it moved between (`--submodule=short`, `diff.submodule=short`,
  `status.submoduleSummary=false`).

A checkout whose helpers were neutralised shows `[helpers disabled]`: its status can differ from
plain git (a file whose clean filter would hide a change shows as modified). Your global and system
git config is trusted. The config is listed again before every scan and diff, but a window of a
few milliseconds remains between that listing and each git call that follows. A sandboxed agent
(for example in a container with only the checkout mounted) that rapidly rewrites `.git/config`,
or flips `HEAD` to activate an `includeIf "onbranch:…"` include, could win that race and get a
filter or diff driver run on the host, outside its sandbox. Git offers no switch to ignore a
repository's local config, so RepoLens cannot close the window itself. For sandboxed agents,
mount `.git` read-only inside the sandbox, or run RepoLens inside the sandbox.

Trusting your global config has a residual: a filter you configured globally (for example
git-lfs's `filter.lfs.*`) still runs on a monitored checkout's content whenever that checkout's
`.gitattributes` names it, as it would for plain git. Only drivers the checkout's own config
defines are neutralised.

## Agent hook configs

`repolens hooks install|remove --client claude|codex` edits the client's hook config
(`~/.claude/settings.json`, `$CODEX_HOME/hooks.json` or `~/.codex/hooks.json`; `--project` for
the checkout's own), backing the previous file up to `<file>.repolens.bak`:

- RepoLens only touches handlers whose command is exactly the form it writes,
  `'<path>/repolens' ingest --client <client> [--db '<file>'] || true`. Your own wrappers, even
  ones that call repolens, are never replaced or removed.
- A config that is a symlink (for example into a dotfiles repository) is refused;
  `--follow-symlink` edits the link's target in place and keeps the link.
- Right before replacing the file RepoLens checks that nobody changed it since it was read
  (same file, size, time and content) and writes nothing if someone did. Claude Code and Codex
  offer no lock, so a window of a few microseconds between that check and the rename remains: a
  setting the client saves in exactly that window is overwritten. Avoid running
  `hooks install`/`remove` while the client is changing its own settings.
- Codex trusts each hook by its position: removing RepoLens entries that sit before other
  entries moves those, and `hooks remove` warns that Codex will ask to trust them again
  (`/hooks`).

## Agent events: what is stored

Agent hooks send events to `repolens ingest`, which keeps only events whose working directory is
inside a monitored checkout: one you added (`repolens add`), or one a running
`repolens <path>...` session watches (with the worktrees it finds). The list lives in
`roots.json` next to the database; `add`, `remove`, `agent-text`, `purge --include-registry`,
`hooks install` and the monitor write it. A session's own entries carry its pid: other writers
keep them while it runs and drop them once it is gone. Without a readable `roots.json` every
event is dropped (and counted as a spool drop).

Containment is by resolved path: a path inside a checkout that leads, through a symlink, outside
every monitored checkout counts as outside. Ingest marks the events it scoped; the monitor scopes
again only events without that mark (queued by an older build, or written by hand), and while
`roots.json` cannot be read it leaves those in the spool rather than store them unfiltered.

- **Stored by default (metadata):** provider and session id, working directory, turn and tool
  ids, tool names, subagent ids and types, status, exit codes, timings, the files the agent
  reported changing inside your checkouts (including paths your exclusions match: their content
  is never shown), and a summary per tool call: the first line of a shell command (nothing after
  a `<<` heredoc) or the agent's own description of it, or the first line of an error, cut short
  and redacted.
- **Models:** each turn's model (turn rows read `claude (sonnet-4-5) · turn 3`), and local model
  calls tagged on their tool line, `[ollama qwen3:32b]`, and counted per turn (`· 1 local`); names
  only, see [Privacy](#privacy).
- **Never stored:** file contents, edit strings, patch bodies, command output, and reported paths
  outside your checkouts (for example `~/.ssh/config`).
- **Prompt and response text is opt-in** per repository: `repolens add --agent-text <repo>` or
  `repolens agent-text <repo> on` (redacted, at most 4 KiB each). Turning it off
  (`agent-text <repo> off`) stops storing new text; text already stored stays until
  `repolens purge`.
- **Redaction is best effort:** common token shapes (the most distinctive ones, such as `ghp_`,
  `github_pat_`, `sk-ant-`, `xoxb-`, `glpat-` and `AKIA` keys, also when glued to other text),
  secret-looking names given a value (`API_KEY=…`, `password: …`, `--token …`), `Authorization` headers, URL credentials and private
  key blocks are replaced with `[REDACTED]`, but a secret in an unusual shape can still be kept.
  Avoid putting secrets on command lines.
- **Where:** `$REPOLENS_DATA_DIR`, else `$XDG_DATA_HOME/repolens` (usually
  `~/.local/share/repolens`): the database `repolens.db`, the hook spool `spool/` (drained into
  the database by the monitor; files it cannot read go to `spool/quarantine/`), `roots.json` and
  `ingest.log` (problems only, never payloads). Everything is private to your user and never
  leaves the machine.

## Develop

```bash
gofmt -l .            # must print nothing
go vet ./...
go test -race ./...
go test ./internal/ui -update   # regenerate golden views after an intended UI change
go run ./cmd/repolens --scenario journey   # fixture data; --scenario agents, --speed 0 (step with "."), --clock
```

Product plan: [`docs/execution-plan.md`](docs/execution-plan.md). Usability test script:
[`docs/m1-usability-test.md`](docs/m1-usability-test.md).

## License

MIT — see [LICENSE](LICENSE).
