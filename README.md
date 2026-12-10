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

Flags: `--scenario journey`, `--clock 2026-12-10T14:20` (fixed "now"), `--speed N`
(playback speed of scripted events; `0` = manual).

Keys: `↑↓`/`jk` move, `tab` switch pane, `enter` open, `esc` back, `space` expand, `1`–`4`
timeline filters, `f` follow/pause/catch up, `n`/`p` next/previous file, `+`/`-` context,
`r` mark reviewed, `t` commit → timeline, `.` next scripted event, `?` help, `q` quit.

## Security

Live mode only reads: every git call uses `--no-optional-locks`, never a pager, never prompts and
has no network access. A monitored checkout's own configuration (`.git/config`,
`config.worktree` and anything they include) is **untrusted**, because RepoLens is meant to watch
agent workspaces and cloned repositories, and git can run programs named there:

- always disabled: `core.fsmonitor` hooks, pagers (`--no-pager`, `GIT_PAGER=cat`),
  signature checks in `git log` (`log.showSignature=false`), external diff tools
  (`--no-ext-diff`, `GIT_EXTERNAL_DIFF` unset) and textconv (`--no-textconv`); `GIT_ASKPASS` and
  `SSH_ASKPASS` are unset;
- per checkout: before its first scan RepoLens lists its config (listing runs nothing) and
  blanks every `filter.<name>.clean/smudge/process` and `diff.<name>.command/textconv` it defines,
  on every call; the list is re-read when one of those config files changes;
- git never runs inside a submodule, where configuration that was never read applies: dirty
  submodules are not inspected (`--ignore-submodules=dirty`) and a submodule change is shown as
  the commit ids it moved between (`--submodule=short`, `diff.submodule=short`,
  `status.submoduleSummary=false`).

A checkout whose helpers were neutralised shows `[helpers disabled]`: its status can differ from
plain git (a file whose clean filter would hide a change shows as modified). Your global and system
git config is trusted. The config files are re-checked before every scan; a program added in the
milliseconds between that check and the git call is not covered, but whatever can write those
files can already run commands as you.

## Develop

```bash
gofmt -l .            # must print nothing
go vet ./...
go test -race ./...
go test ./internal/ui -update   # regenerate golden views after an intended UI change
```

Usability test script: [`docs/m1-usability-test.md`](docs/m1-usability-test.md).
