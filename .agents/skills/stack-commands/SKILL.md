---
name: stack-commands
description: >-
  Canonical test, lint, build, and run commands for RepoLens (Go, Bubble Tea).
  Use when running checks, verifying work, or when unsure which command to invoke.
---

# Stack commands (`go`)

Run from the project root. Requires the Go toolchain (`go version`); if it is missing, stop and
tell the user (agents never install packages).

## Test

```bash
go test ./...
go test -race ./...        # before merge-ready; concurrency matters for reconciliation/ingest
```

## Lint / format

```bash
gofmt -l .                 # must print nothing
go vet ./...
```

Optional when installed: `golangci-lint run`.

## Dev / run

```bash
go run ./cmd/repolens      # milestone 1: fixture scenario, no live data
```

## Build

```bash
go build -o bin/repolens ./cmd/repolens
```

## Other

- Module bootstrap (once, by builder): `go mod init github.com/psfranchi/repolens`, then `go mod tidy` after adding deps.
- No migrations until milestone 3 (SQLite); document them here when they exist.
