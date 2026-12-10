# Stack brief (go)

RepoLens: a local-first terminal monitor for Git repos, worktrees and coding-agent activity.
Product plan: [`docs/execution-plan.md`](../../docs/execution-plan.md). Engine routing: [`docs/engine-routing.md`](../../docs/engine-routing.md).

> Status: greenfield. The stack comes from the plan; `go.mod` is not created yet. Until it is,
> commands below are the **planned** ones; once the module exists, the repo is the source of truth.

## Identity

- Stack name: `go`
- Language / runtime: Go 1.27 (module `github.com/psfranchi/repolens`)
- Framework: Bubble Tea (TUI, + Bubbles / Lip Gloss), native `git` CLI, SQLite (from milestone 3)

## Layout (planned)

- Entry point: `cmd/repolens/` (single binary; `repolens ingest …` subcommand for agent events later)
- UI (no capture deps): `internal/ui/` — overview, timeline, diff, commit detail
- Fixture scenarios (drive UI + tests): `internal/scenario/` — the plan's example journey
- Git collector: `internal/gitsrc/` (milestone 2) · store: `internal/store/` (milestone 3) · agent adapters: `internal/adapter/{codex,claude}/` (milestones 4–5)
- Tests: `*_test.go` next to code; golden/fixture files under `testdata/`
- Config / data: outside monitored repos (XDG dirs); no secrets in the repo

## Canonical commands

Prefer the `stack-commands` skill. Summary:

| Action | Command |
|--------|---------|
| Test | `go test ./...` |
| Lint / format | `gofmt -l .` (must print nothing) · `go vet ./...` |
| Dev / run | `go run ./cmd/repolens` |
| Build | `go build -o bin/repolens ./cmd/repolens` |

## Conventions

- UI navigation stays independent from capture: UI consumes a model fed either by `internal/scenario` fixtures or live collectors.
- Git is authoritative for staging/commits: use `git` with machine-readable output (`status --porcelain=v2 -z`, `worktree list --porcelain`), never parse human output.
- Every screen must render at 80 columns and in a narrow pane; text labels alongside color.
- Avoid: cgo-only dependencies without need, copying whole repos or raw transcripts into storage, network calls (product is offline).
- Testing: table-driven tests; UI tested via model `Update`/`View` with fixture scenarios (teatest/golden files) rather than a real terminal.
