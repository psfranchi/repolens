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
go run ./cmd/repolens                          # registered repos live, else demo fixture
go run ./cmd/repolens --scenario journey       # fixture only (never opens the DB)
go run ./cmd/repolens --db /tmp/rl.db add .    # separate history for experiments
```

## Build

```bash
go build -o bin/repolens ./cmd/repolens
```

## Other

- Module bootstrap (once, by builder): `go mod init github.com/psfranchi/repolens`, then `go mod tidy` after adding deps
  (until M3 phase 9 imports it, tidy drops `github.com/fsnotify/fsnotify`; keep it in go.mod).

## Migrations (SQLite history, M3)

- Database: `$REPOLENS_DATA_DIR/repolens.db`, else `$XDG_DATA_HOME/repolens/repolens.db`
  (default `~/.local/share/repolens/`); dir 0700, file 0600. `--db <file>` overrides it for
  every command. It must not live inside a monitored checkout (exit 2). Tests always use
  `t.TempDir()` and `--db`.
- Monitor lock: `<db>.lock` (flock). `add` / `remove` / `list` do not take it.
- Schema: embedded `internal/store/migrations/NNNN_name.sql`, numbered 1..N without gaps,
  applied in order at `store.Open`, one transaction each, tracked by `PRAGMA user_version`.
  Forward-only: never edit a released migration; add the next number.
- Backup: before migrating a database that already has a schema, it is copied to
  `<db>.bak-v<N>` (`VACUUM INTO`). Rollback = quit RepoLens and copy the backup over the
  database (delete `<db>-wal` / `<db>-shm`). A database from a newer RepoLens is refused
  (`database is from a newer RepoLens (vN)`, exit 2).
- After adding a migration, refresh the schema golden:

```bash
go test ./internal/store -run SchemaGolden -update
go test -race ./internal/store
```
