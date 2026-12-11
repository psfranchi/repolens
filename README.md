# RepoLens

Watch what your coding agents change, across all your repositories, from one terminal.

RepoLens is a local-first terminal monitor for Git repositories, worktrees and coding-agent
activity (Claude Code, Codex). Leave it running in a pane while agents work: it shows which
checkout changed, which files and versions, which agent turn reported each change and which
changes nobody reported, opens the exact hunk, and tells whether it was committed. Everything
stays on your machine: RepoLens makes no network calls of its own and stops git from fetching
missing objects lazily (see [Security](#security) for the limits).

## Install

Linux (amd64, arm64) release binaries are on the GitHub releases page. Download the binary for
your machine (`uname -m`: `x86_64` → `amd64`, `aarch64` → `arm64`) and `SHA256SUMS`, check it,
and install it **as `repolens`** (hook entries are only recognised under that name):

```bash
sha256sum --check --ignore-missing SHA256SUMS
install -D -m 0755 repolens_v0.1.0_linux_amd64 ~/.local/bin/repolens   # arm64: repolens_v0.1.0_linux_arm64
repolens --version
```

`~/.local/bin` must be on your `PATH` (add `export PATH="$HOME/.local/bin:$PATH"` to your shell
profile if `repolens` is not found). A symlink named `repolens` to a versioned file also works
(`ln -s repolens_v0.1.0_linux_amd64 ~/.local/bin/repolens`): `hooks install` then writes the
link's path, so upgrades only move the link.

Or build from source (Go 1.27.4 or newer, as `go.mod` requires; `go install` names the binary
`repolens`; macOS and Windows build too, untested):

```bash
go install github.com/psfranchi/repolens/cmd/repolens@latest
```

## Quick start

```bash
cd ~/src/myproject
repolens add .        # register a checkout (its linked worktrees come along)
repolens              # watch every registered checkout; q quits
```

`repolens` with no checkouts registered plays a demo. `repolens <path>...` watches paths now
without registering them: while it runs, those checkouts (and linked worktrees it finds) are
monitored like registered ones, snapshots and agent events included. `repolens list` shows what
is registered; `repolens remove <path|name>` stops monitoring (history is kept).

The overview lists projects and worktrees with labels such as `[2 modified]`, `[unseen commit]`
or `[active]`; `enter` opens a worktree's timeline of saves, stages, commits and agent turns;
`enter` on a change opens its diff, frozen at the version RepoLens saw (`v1`, `v2`, ...), with
whether it is staged, committed or gone. If RepoLens was not running, the timeline says so
(`RepoLens was not running 14:02–15:40`), and what changed meanwhile is shown at the time it was
found.

## Agent setup

RepoLens learns about agent turns from the clients' hooks. Install them once per client:

```bash
repolens hooks install --client claude    # ~/.claude/settings.json
repolens hooks install --client codex     # $CODEX_HOME/hooks.json or ~/.codex/hooks.json
repolens hooks status                     # both clients, both scopes, and event health
```

- `--user` (default) edits your user config; `--project` edits the current checkout's own
  (`.claude/settings.local.json`, personal, keep it out of commits; or `.codex/hooks.json`).
  `--dry-run` shows the change without writing it.
- **Codex trust step:** Codex runs new or changed hooks only once you trust them. Start Codex,
  run `/hooks` and trust the RepoLens entries. `codex exec` cannot ask, so do this before
  scripted runs. `repolens hooks status` reports what it can see of the trust.
- Scripted `codex exec` runs can also be piped in: `codex exec --json "..." | repolens ingest
  --client codex-exec --tee` (`--tee` passes the stream through).
- Hooks only queue events (about 2 ms per call, always exit 0); the running monitor records
  them. Events received while no monitor runs wait in the spool.
- In the status bar, `agents: claude 12s · codex —` is the time since each client's last event
  (`—` none yet, `!` dropped events or errors).
- Remove: `repolens hooks remove --client claude` (and `--client codex`). Only RepoLens's own
  entries are removed; the previous file is kept as `<file>.repolens.bak`.

In the timeline, changes carry their source: `(reported·claude)` the agent reported the change,
`(during claude)` it happened while a Claude turn ran but no agent reported it, `(observed)` git
only. Press `4` for agent work only, `enter` on an agent row for the turn (tools, reported files,
what else changed during it), `i` on a change for the turn it happened during.

## Keys

`↑↓`/`jk` move, `g`/`home` newest row, `tab` switch pane, `enter` open, `esc` back,
`space` expand, `1`–`4` timeline filters (all / files / commits / agent work), `i` agent turn of
a change, `f` follow/pause/catch up (moving the cursor pauses following; `f` resumes),
`n`/`p` next/previous file, `+`/`-` context, `r` mark reviewed, `v` newest version of the file,
`c` compare with the reviewed or prior version, `t` commit → timeline, `?` help, `q` quit.

## Privacy

| | |
|---|---|
| **Stored** | File versions and diffs of the changes RepoLens observes in monitored checkouts (bounded snapshots; files whose name matches the snapshot exclusions are not snapshotted, see below), commits, review marks, and agent metadata: session and turn ids, tool names, status, timings, reported paths inside monitored checkouts, a short redacted summary per tool call |
| **Not stored** | Agent file contents, edit strings, patch bodies, command output, reported paths outside monitored checkouts, anything from checkouts that are not monitored |
| **Opt-in** | Prompt and response text, per repository: `repolens add --agent-text <path>` or `repolens agent-text <path> on` (redacted, at most 4 KiB each) |
| **Purge** | `repolens purge --older-than 30d`, `--repo <path\|name>` or `--all` (dry run unless `--yes`); `repolens remove --purge --yes <path>`. `--all` also deletes agent events still queued in the spool and its quarantine; `--older-than` and `--repo` cover the database only (queued events are stored at the next monitor start and can be purged then). History older than 30 days is pruned automatically |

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
