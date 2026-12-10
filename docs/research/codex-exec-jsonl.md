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
