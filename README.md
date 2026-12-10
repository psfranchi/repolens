# RepoLens

A local-first terminal monitor for Git repositories, worktrees and coding-agent activity: see what
changed while you were away, open the exact hunk, and tell whether it was committed.

**Status: milestone 1 — UI prototype.** It runs on fixed scenario data only; there is no Git
collection, storage or agent integration yet. See [`docs/execution-plan.md`](docs/execution-plan.md).

## Run

Requires Go 1.27+.

```bash
go run ./cmd/repolens                  # journey scenario, scripted events play in real time
go run ./cmd/repolens --speed 0        # events only when you press "."
go build -o bin/repolens ./cmd/repolens
```

Flags: `--scenario journey|agents`, `--clock 2026-12-10T14:20` (fixed "now"), `--speed N`
(playback speed of scripted events; `0` = manual).

Keys: `↑↓`/`jk` move, `g`/`home` newest row, `tab` switch pane, `enter` open, `esc` back,
`space` expand, `1`–`4` timeline filters, `i` agent turn of a change, `f` follow/pause/catch up
(moving the cursor pauses following; `f` resumes), `n`/`p` next/previous file, `+`/`-` context,
`r` mark reviewed, `t` commit → timeline, `.` next scripted event, `?` help, `q` quit.

## Security

Live mode only reads: every git call uses `--no-optional-locks`, never a pager, never prompts and
has no network access. A monitored checkout's own configuration (`.git/config`,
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
inside a checkout you added (`repolens add`). The list lives in `roots.json` next to the
database; `add`, `hooks install` and the monitor write it. Without a readable `roots.json` every
event is dropped (and counted as a spool drop).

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
- **Redaction is best effort:** common token shapes, secret-looking names given a value
  (`API_KEY=…`, `password: …`, `--token …`), `Authorization` headers, URL credentials and private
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
```

Usability test script: [`docs/m1-usability-test.md`](docs/m1-usability-test.md).

## License

MIT — see [LICENSE](LICENSE).
