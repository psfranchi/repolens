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

## Develop

```bash
gofmt -l .            # must print nothing
go vet ./...
go test -race ./...
go test ./internal/ui -update   # regenerate golden views after an intended UI change
```

Usability test script: [`docs/m1-usability-test.md`](docs/m1-usability-test.md).
