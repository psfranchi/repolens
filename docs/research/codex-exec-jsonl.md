# Codex `exec --json` event sample (codex-cli 0.172.0)

Captured 2026-12-10 for milestone 4 (plan: "validate a real sample in week 1").
Command: `codex exec --json -s read-only -C <scratch repo> -` with the brief on stdin, in a
throwaway one-commit repo. Read-only sandbox, so **no file-change events** in this sample.

## Event types seen

| `type` | Payload | Notes |
|--------|---------|-------|
| `thread.started` | `thread_id` (UUID) | Session boundary → `session` entity |
| `turn.started` | — | Turn boundary |
| `item.started` / `item.completed` | `item.id`, `item.type`, … | Same `item.id` links start/completion |
| ↳ `agent_message` | `text` | Assistant text (opt-in storage per plan) |
| ↳ `command_execution` | `command`, `aggregated_output`, `exit_code`, `status` (`in_progress`/`completed`) | Commands can overlap (two started before either completed) |
| `turn.completed` | `usage` (input/cached/output/reasoning tokens) | |

## Design consequences for the adapter

1. **No timestamps and no cwd in events.** RepoLens must stamp observation time at ingest and get
   the checkout from the invoking workflow (`-C` / cwd of the `ingest` wrapper). "Provider time"
   from the plan is absent in this version: store it as null, don't invent it.
2. **Commands are shell strings** (`/usr/bin/zsh -lc '…'`) — a shell edit (`sed -i`, `>`) shows only as
   a command; attribute resulting file changes as *observed during the turn*, not *reported*.
3. Items interleave: key in-flight items by `(thread_id, item.id)`; tolerate a `completed` without `started`.
4. Still needed: a **workspace-write sample** for `file_change` items, a failing command / error
   event, and an interrupted run (Ctrl-C / timeout) to define failure states.

## Raw sample

```jsonl
{"type":"thread.started","thread_id":"01a26146-cf1c-7a43-af62-b273918c6f33"}
{"type":"turn.started"}
{"type":"item.completed","item":{"id":"item_0","type":"agent_message","text":"I’ll read `calc.go` and check the local Git status and history without modifying files."}}
{"type":"item.started","item":{"id":"item_1","type":"command_execution","command":"/usr/bin/zsh -lc 'git log --oneline'","aggregated_output":"","exit_code":null,"status":"in_progress"}}
{"type":"item.started","item":{"id":"item_2","type":"command_execution","command":"/usr/bin/zsh -lc 'GIT_OPTIONAL_LOCKS=0 git status'","aggregated_output":"","exit_code":null,"status":"in_progress"}}
{"type":"item.completed","item":{"id":"item_1","type":"command_execution","command":"/usr/bin/zsh -lc 'git log --oneline'","aggregated_output":"b671d42 init\n","exit_code":0,"status":"completed"}}
{"type":"item.completed","item":{"id":"item_2","type":"command_execution","command":"/usr/bin/zsh -lc 'GIT_OPTIONAL_LOCKS=0 git status'","aggregated_output":"On branch main\nnothing to commit, working tree clean\n","exit_code":0,"status":"completed"}}
{"type":"item.started","item":{"id":"item_3","type":"command_execution","command":"/usr/bin/zsh -lc 'cat calc.go'","aggregated_output":"","exit_code":null,"status":"in_progress"}}
{"type":"item.completed","item":{"id":"item_3","type":"command_execution","command":"/usr/bin/zsh -lc 'cat calc.go'","aggregated_output":"package main\n\nfunc add(a, b int) int { return a - b }\n","exit_code":0,"status":"completed"}}
{"type":"item.completed","item":{"id":"item_4","type":"agent_message","text":"In `calc.go`, `add` subtracts its second argument from its first, so `add(5, 3)` returns `2` instead of `8`. The function should return `a + b`."}}
{"type":"turn.completed","usage":{"input_tokens":35127,"cached_input_tokens":31232,"cache_write_input_tokens":0,"output_tokens":133,"reasoning_output_tokens":0}}
```

## Write-mode, failure and interrupt samples (codex-cli 0.172.0, 2026-12-10)

Scratch repo, `codex exec --json -s workspace-write`: fix a bug, add a test, delete a file, run `false`.
Second run: `sleep 60` killed with SIGINT after 25 s.

| Finding | Adapter consequence |
|---------|---------------------|
| `file_change` item: `changes[]` of `{path, kind}` with `kind` = `add` / `update`; paths are **absolute** | Map to checkout by path prefix; store repo-relative paths |
| `rm -- notes.txt` was a `command_execution` — **no `file_change` for the delete** | Deletes/renames via shell are only *observed* (Git/fs), never *reported*. Label them so |
| Failed command: `status: "failed"`, non-zero `exit_code` (also for sandbox failures) | Show failed operations in the interaction detail |
| Interrupted run: stream **ends with no `turn.completed`** and an `item.started` that never completes | On EOF without `turn.completed`: mark turn `interrupted`, close open items as `unknown` |
| `turn.completed.usage` has token counts only; still no timestamps or cwd | Stamp observation time at ingest (as before) |

Dev note: inside the Codex sandbox `/snap/bin/go` fails (`snap-confine … Refusing to continue`).
Codex found `GOTOOLCHAIN=local GOENV=off GOCACHE=$(mktemp -d) /snap/go/current/bin/go test …` works.
Put that line in any Codex builder brief that must run Go tests.

### Raw: write sample
```jsonl
{"type":"thread.started","thread_id":"01a2615a-f2c1-7941-875d-db98b22204fb"}
{"type":"turn.started"}
{"type":"item.completed","item":{"id":"item_0","type":"agent_message","text":"I’ll check the scratch repo, make the requested changes, and run the test and `false`."}}
{"type":"item.started","item":{"id":"item_1","type":"command_execution","command":"/usr/bin/zsh -lc \"git status --short && rg --files -g 'AGENTS.md' -g '*.go' -g 'go.mod' -g 'notes.txt' && cat calc.go\"","aggregated_output":"","exit_code":null,"status":"in_progress"}}
{"type":"item.completed","item":{"id":"item_1","type":"command_execution","command":"/usr/bin/zsh -lc \"git status --short && rg --files -g 'AGENTS.md' -g '*.go' -g 'go.mod' -g 'notes.txt' && cat calc.go\"","aggregated_output":"calc.go\nnotes.txt\npackage main\n\nfunc add(a, b int) int { return a - b }\n","exit_code":0,"status":"completed"}}
{"type":"item.started","item":{"id":"item_2","type":"file_change","changes":[{"path":"<scratch>/calc.go","kind":"update"},{"path":"<scratch>/calc_test.go","kind":"add"}],"status":"in_progress"}}
{"type":"item.completed","item":{"id":"item_2","type":"file_change","changes":[{"path":"<scratch>/calc.go","kind":"update"},{"path":"<scratch>/calc_test.go","kind":"add"}],"status":"completed"}}
{"type":"item.started","item":{"id":"item_3","type":"command_execution","command":"/usr/bin/zsh -lc 'rm -- notes.txt'","aggregated_output":"","exit_code":null,"status":"in_progress"}}
{"type":"item.completed","item":{"id":"item_3","type":"command_execution","command":"/usr/bin/zsh -lc 'rm -- notes.txt'","aggregated_output":"","exit_code":0,"status":"completed"}}
{"type":"item.started","item":{"id":"item_4","type":"command_execution","command":"/usr/bin/zsh -lc 'git status --short && git diff --check'","aggregated_output":"","exit_code":null,"status":"in_progress"}}
{"type":"item.completed","item":{"id":"item_4","type":"command_execution","command":"/usr/bin/zsh -lc 'git status --short && git diff --check'","aggregated_output":" M calc.go\n D notes.txt\n?? calc_test.go\n","exit_code":0,"status":"completed"}}
{"type":"item.started","item":{"id":"item_5","type":"command_execution","command":"/usr/bin/zsh -lc false","aggregated_output":"","exit_code":null,"status":"in_progress"}}
{"type":"item.completed","item":{"id":"item_5","type":"command_execution","command":"/usr/bin/zsh -lc false","aggregated_output":"","exit_code":1,"status":"failed"}}
{"type":"item.started","item":{"id":"item_6","type":"command_execution","command":"/usr/bin/zsh -lc 'go test calc.go calc_test.go'","aggregated_output":"","exit_code":null,"status":"in_progress"}}
{"type":"item.completed","item":{"id":"item_6","type":"command_execution","command":"/usr/bin/zsh -lc 'go test calc.go calc_test.go'","aggregated_output":"snap-confine has elevated permissions and is not confined but should be. Refusing to continue to avoid permission escalation attacks\nPlease make sure that the snapd.apparmor service is enabled and started.\n","exit_code":1,"status":"failed"}}
{"type":"item.started","item":{"id":"item_7","type":"command_execution","command":"/usr/bin/bash -lc 'command -v go; ls /usr/local/go/bin/go /snap/go/current/bin/go /usr/lib/go*/bin/go 2>/dev/null'","aggregated_output":"","exit_code":null,"status":"in_progress"}}
{"type":"item.completed","item":{"id":"item_7","type":"command_execution","command":"/usr/bin/bash -lc 'command -v go; ls /usr/local/go/bin/go /snap/go/current/bin/go /usr/lib/go*/bin/go 2>/dev/null'","aggregated_output":"/snap/bin/go\n/snap/go/current/bin/go\n","exit_code":2,"status":"failed"}}
{"type":"item.started","item":{"id":"item_8","type":"command_execution","command":"/usr/bin/zsh -lc 'GOTOOLCHAIN=local GOENV=off GOCACHE=$(mktemp -d) /snap/go/current/bin/go test calc.go calc_test.go'","aggregated_output":"","exit_code":null,"status":"in_progress"}}
{"type":"item.completed","item":{"id":"item_8","type":"command_execution","command":"/usr/bin/zsh -lc 'GOTOOLCHAIN=local GOENV=off GOCACHE=$(mktemp -d) /snap/go/current/bin/go test calc.go calc_test.go'","aggregated_output":"ok  \tcommand-line-arguments\t0.001s\n","exit_code":0,"status":"completed"}}
{"type":"item.completed","item":{"id":"item_9","type":"agent_message","text":"Fixed `add` to return `a + b`, added one test that passed, and deleted `notes.txt`. Ran `false` once as requested. It failed with exit code 1. No files were renamed and no commit was made."}}
{"type":"turn.completed","usage":{"input_tokens":109695,"cached_input_tokens":96000,"cache_write_input_tokens":0,"output_tokens":491,"reasoning_output_tokens":0}}
```

### Raw: interrupted sample
```jsonl
{"type":"thread.started","thread_id":"01a2615b-5244-7a12-a1d4-5707b5a990dc"}
{"type":"turn.started"}
{"type":"item.completed","item":{"id":"item_0","type":"agent_message","text":"I’ll run `sleep 60` in the repository and wait for it to finish."}}
{"type":"item.started","item":{"id":"item_1","type":"command_execution","command":"/usr/bin/zsh -c 'sleep 60'","aggregated_output":"","exit_code":null,"status":"in_progress"}}
```
