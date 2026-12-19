# Agent hook payloads: Claude Code 2.1.341, Codex 0.175

Captured 2026-12-10 for milestones 4–5 (plan `.agentic/plans/2026-12-10-m45-agents.md`, phase 0).
Samples are sanitized: checkout path → `<repo>`, home → `~`, scratch dir → `<tmp>`, prompts and
assistant text → placeholders. Exec JSONL (no hooks) is in [`codex-exec-jsonl.md`](codex-exec-jsonl.md).

## Method

- Claude: throwaway one-commit repo with a project `.claude/settings.json` that registers a
  logging command (`cat` stdin to a file with a receive timestamp) for every hook event name,
  then tiny `claude -p --model haiku --permission-mode acceptEdits` runs: Write + `rm` + background
  subagent; Read + Edit + failing Bash + Read of a missing file; Read + NotebookEdit; two
  concurrent sessions in the same checkout; SIGINT during a long Bash call; an unknown model.
- Codex hooks 0.175: the docs (`learn.chatgpt.com/docs/hooks`) plus one real capture after the
  user's one-time `/hooks` trust step in a scratch repo: `codex exec --json` writing `hello.txt`
  with `apply_patch` (add, then update) and deleting it with `rm`, with a logging command
  registered for every hook event. Hooks and exec stream were captured from the same run.
- Codex exec `--json` 0.175: one write run (`apply_patch` add + `rm`). Same schema as 0.172.

## Claude Code 2.1.341

### Common fields

| Field | Notes |
|-------|-------|
| `session_id` | UUID, stable for the session; distinct per concurrent `claude -p` |
| `transcript_path` | `~/.claude/projects/<mangled cwd>/<session>.jsonl` — never stored; at a main-agent `Stop` ingest reads its last ≤ 256 KiB for one field, the `message.model` of the last non-sidechain assistant message (`agent.TranscriptModel`; v0.1.7) |
| `model` | **Not on any event** in the 2.1.341 `claude -p` captures (SessionStart included). The docs list it on an interactive `SessionStart`; parsed when present |
| `cwd` | Session working directory (absolute) |
| `hook_event_name` | Event name |
| `prompt_id` | UUID of the current user turn; present on every event after the first prompt (also SubagentStart/Stop, SessionEnd). Use it as the **turn key** |
| `permission_mode`, `effort` | Present on most turn events; ignored |
| `agent_id`, `agent_type` | Only on events fired inside a subagent (and SubagentStart/Stop) |

No event carries a timestamp: RepoLens stamps receive time at ingest.

### Events

| Event | Specific fields | Seen |
|-------|-----------------|------|
| `SessionStart` | `source` (`startup`, …) | yes |
| `UserPromptSubmit` | `prompt` (full user text) | yes |
| `PreToolUse` | `tool_name`, `tool_input`, `tool_use_id` | yes (not needed) |
| `PostToolUse` | + `tool_response`, `duration_ms` | yes |
| `PostToolUseFailure` | `tool_name`, `tool_input`, `tool_use_id`, `error` (string), `is_interrupt`, `duration_ms`; **no** `tool_response` | yes |
| `PostToolBatch` | `tool_calls[]` with response text | yes (not needed) |
| `SubagentStart` | `agent_id`, `agent_type` | yes |
| `SubagentStop` | `agent_id`, `agent_type`, `agent_transcript_path`, `last_assistant_message`, `background_tasks` | yes |
| `Stop` | `stop_hook_active`, `last_assistant_message`, `background_tasks[]` (`id`, `type`, `status`, …), `session_crons` | yes |
| `StopFailure` | `error` (e.g. `model_not_found`), `last_assistant_message`; no `permission_mode` | yes (unknown model) |
| `SessionEnd` | `reason` (`other` in every `-p` run) | yes |
| `InstructionsLoaded` | `file_path`, `memory_type`, `load_reason` | yes (not needed) |
| `Interrupt` | — | **not seen**: SIGINT to `claude -p` fired no Stop/Interrupt, only `SessionEnd` (`reason: other`). Interactive Esc/Ctrl-C needs a manual capture |

### Tool payloads (PostToolUse)

| Tool | Path field | Response | Notes |
|------|------------|----------|-------|
| `Write` | `tool_input.file_path` | `type` = `create` (new file) / `update`, `filePath`, **`content`** | Content in input and response: never store |
| `Edit` | `tool_input.file_path` | `filePath`, `oldString`, `newString`, **`originalFile`**, `structuredPatch` | No `type`; always an update |
| `NotebookEdit` | `tool_input.notebook_path` | `notebook_path`, **`original_file`**, **`updated_file`**, `edit_mode` | A call refused by validation (notebook not read yet) fires **no** hook |
| `MultiEdit` | — | — | Not offered in 2.1.341 (the model reported no such tool); keep parsing `file_path` if it reappears |
| `Bash` | — | `stdout`, `stderr`, `interrupted` | A shell edit/delete (`rm`, `echo >`) is only a command; files it touches are observed, never reported |
| `Read` | `tool_input.file_path` | full file content | Not a change |
| `Agent` | — | `isAsync`, `status: async_launched`, `agentId` | Background subagent launch |

### Behaviour

- Background subagents: `Stop` fires while they run (`background_tasks[]` lists them); their
  tool events carry the parent `prompt_id` plus `agent_id`; `SubagentStop` comes later, followed by
  a synthetic `UserPromptSubmit` whose prompt starts with `<task-notification>` (new `prompt_id`)
  and its own `Stop`. Treat that prompt as a continuation of the session's work, not user input.
- Two concurrent sessions in one checkout: events interleave; separated only by `session_id`.
- Project hooks fire in `-p` runs even when the workspace trust dialog was never accepted.
- `duration_ms` on Post events lets the start time be estimated (`recv − duration_ms`).
- Hook entries accept `"async": true` (does not block the agent).

### Samples

```jsonl
{"session_id":"786ce8e2-…","cwd":"<repo>","hook_event_name":"SessionStart","source":"startup"}
{"session_id":"786ce8e2-…","cwd":"<repo>","prompt_id":"d76c37a4-…","permission_mode":"acceptEdits","hook_event_name":"UserPromptSubmit","prompt":"<prompt>"}
{"session_id":"786ce8e2-…","cwd":"<repo>","prompt_id":"d76c37a4-…","hook_event_name":"PostToolUse","tool_name":"Edit","tool_input":{"file_path":"<repo>/a.txt","old_string":"line1","new_string":"LINE1","replace_all":false},"tool_response":{"filePath":"<repo>/a.txt","oldString":"line1","newString":"LINE1","originalFile":"line1\nline2\n","structuredPatch":[{"oldStart":1,"oldLines":2,"newStart":1,"newLines":2,"lines":["-line1","+LINE1"," line2"]}],"userModified":false,"replaceAll":false},"tool_use_id":"toolu_01Pi…","duration_ms":4}
{"session_id":"786ce8e2-…","cwd":"<repo>","prompt_id":"d76c37a4-…","hook_event_name":"PostToolUseFailure","tool_name":"Bash","tool_input":{"command":"false","description":"Run false command"},"tool_use_id":"toolu_01DB…","error":"Exit code 1","is_interrupt":false,"duration_ms":370}
{"session_id":"786ce8e2-…","cwd":"<repo>","prompt_id":"d76c37a4-…","hook_event_name":"PostToolUseFailure","tool_name":"Read","tool_input":{"file_path":"<repo>/missing.txt"},"tool_use_id":"toolu_01QB…","error":"File does not exist. …","is_interrupt":false,"duration_ms":2}
{"session_id":"40571ad8-…","cwd":"<repo>","prompt_id":"bd254803-…","hook_event_name":"PostToolUse","tool_name":"NotebookEdit","tool_input":{"notebook_path":"<repo>/nb.ipynb","cell_id":"c0","new_source":"y = 2","edit_mode":"replace"},"tool_response":{"new_source":"y = 2","old_source":"x = 1","cell_type":"code","edit_mode":"replace","cell_id":"c0","error":"","notebook_path":"<repo>/nb.ipynb","original_file":"…","updated_file":"…"},"tool_use_id":"toolu_01QC…","duration_ms":3}
{"session_id":"88a7d536-…","cwd":"<repo>","prompt_id":"076ee5bd-…","hook_event_name":"PostToolUse","tool_name":"Write","tool_input":{"file_path":"<repo>/b.txt","content":"b"},"tool_response":{"type":"create","filePath":"<repo>/b.txt","content":"b","structuredPatch":[],"originalFile":null,"userModified":false},"tool_use_id":"toolu_01Mr…","duration_ms":4}
{"session_id":"786ce8e2-…","cwd":"<repo>","prompt_id":"d76c37a4-…","hook_event_name":"Stop","stop_hook_active":false,"last_assistant_message":"<assistant message>","background_tasks":[],"session_crons":[]}
{"session_id":"0ccff46a-…","cwd":"<repo>","prompt_id":"a99776a7-…","hook_event_name":"StopFailure","error":"model_not_found","last_assistant_message":"<assistant message>"}
{"session_id":"786ce8e2-…","cwd":"<repo>","prompt_id":"d76c37a4-…","hook_event_name":"SessionEnd","reason":"other"}
```

The background-subagent sequence (Write → `rm` → async Agent → Stop with `background_tasks` →
SubagentStop → `<task-notification>` prompt → Stop → SessionEnd) is the fixture
`internal/agent/testdata/claude-session.jsonl`.

## Codex 0.175 hooks

Config: `~/.codex/hooks.json` (user), `.codex/hooks.json` (trusted project), or `[hooks]` in
`config.toml`; structure `hooks → event → [{matcher, hooks: [{type: "command", command, timeout, async}]}]`.
Trust: every non-managed hook must be trusted in `/hooks`; trust is recorded per hook hash, so a
changed or new entry is skipped until re-trusted. `codex exec` cannot prompt for trust: untrusted
hooks never run there; **trusted hooks do fire under `codex exec`** (captured). Timeouts in
seconds, default 600; `SessionEnd`/`Interrupt` max 3 (exec reports "clamping SessionEnd hook
timeout to 3s" as an `error` item on its JSON stream). `async: true` is documented.

Common fields: `session_id`, `transcript_path`, `cwd`, `hook_event_name`, `model` (e.g.
`gpt-6.2-sol`; on every captured event except `SessionEnd`, stored as the session/turn model),
`permission_mode`; turn-scoped events add `turn_id` (a UUID, the turn key; same value on every
event of the turn). No timestamps.

| Event | Specific fields (captured unless marked docs) |
|-------|-----------------|
| `SessionStart` | `source` (`startup`; docs: `resume`/`clear`/`compact`/`fork`) |
| `SessionEnd` | `reason` (`other`). **Fired twice** at the end of the exec run: once for the run's session, once for another session id that sent no other event. The store ignores a SessionEnd of a session it never saw and one repeating the session's last end within 5 s |
| `UserPromptSubmit` | `turn_id`, `prompt` |
| `PreToolUse` | `turn_id`, `tool_name`, `tool_use_id` (`exec-<uuid>`), `tool_input`, `tool_target_is_remote` |
| `PostToolUse` | + `tool_response`: a **string**, `"Exit code: N\nWall time: …\nOutput:\n…"` for `apply_patch`; empty for the `rm` Bash call. RepoLens reads only the leading `Exit code: N` (status failed when N ≠ 0) |
| `Stop` | `turn_id`, `stop_hook_active`, `last_assistant_message` |
| `Pre/PostModelRequest` | `kind`, `request_id`, `attempt_number`, `thread_id` (= `session_id`), `turn_id`; Post adds `status`, `token_usage`, `response_id`. Not used |
| `SubagentStart` / `SubagentStop` | docs: `turn_id`, `agent_id`, `agent_type` (+ `agent_transcript_path`, `last_assistant_message` on Stop). Not captured |
| `Interrupt` | docs: `turn_id`. Not captured |

`apply_patch` reports `tool_name: "apply_patch"` with the patch text in `tool_input.command`; the
Bash tool reports `tool_name: "Bash"`, `tool_input.command` the plain command (`rm hello.txt`).
Patch header paths are **relative to `cwd`** (`*** Add File: hello.txt`); RepoLens resolves them
against `cwd` and keeps only the headers.

Correlation with `codex exec --json`: the hook `session_id` **equals** the exec stream's
`thread.started.thread_id` (and the model-request hooks' `thread_id`). The exec stream then owns
the turn lifecycle (`agent.Tracker.Normalize`): hook lifecycle events are dropped, hook
`apply_patch` and `Bash` calls are dropped too (the stream reports them as `file_change` and
`command_execution` items, so each call counts once), and other hook tool calls move to the exec
turn. Fixtures: `internal/agent/testdata/codex-hooks.jsonl` (hook payloads)
and `codex-exec-hooks-run.jsonl` (the exec stream of the same run).

Sample (sanitized, one turn):

```jsonl
{"session_id":"01a26232-…","cwd":"<repo>","hook_event_name":"UserPromptSubmit","turn_id":"01a26232-c051-…","prompt":"<prompt>"}
{"session_id":"01a26232-…","cwd":"<repo>","hook_event_name":"PostToolUse","turn_id":"01a26232-c051-…","tool_name":"apply_patch","tool_input":{"command":"*** Begin Patch\n*** Add File: hello.txt\n+hi\n*** End Patch"},"tool_response":"Exit code: 0\nWall time: 0 seconds\nOutput:\nSuccess. Updated the following files:\nA hello.txt\n","tool_use_id":"exec-83fecda0-…"}
{"session_id":"01a26232-…","cwd":"<repo>","hook_event_name":"PostToolUse","turn_id":"01a26232-c051-…","tool_name":"Bash","tool_input":{"command":"rm hello.txt"},"tool_response":"","tool_use_id":"exec-ff1aa2ee-…"}
{"session_id":"01a26232-…","cwd":"<repo>","hook_event_name":"Stop","turn_id":"01a26232-c051-…","stop_hook_active":false,"last_assistant_message":"<text>"}
{"session_id":"01a26232-…","cwd":"<repo>","hook_event_name":"SessionEnd","reason":"other"}
{"session_id":"01a26231-…","cwd":"<repo>","hook_event_name":"SessionEnd","reason":"other"}
```

Still open: hooks in a sandboxed interactive session writing the spool dir, when `Interrupt`
fires, subagent payloads.

## Comparison

| | Claude hooks 2.1.341 | Codex hooks 0.175 | Codex exec `--json` 0.175 |
|---|---|---|---|
| Session id | `session_id` | `session_id` | `thread.started.thread_id` |
| Turn key | `prompt_id` | `turn_id` | none: count `turn.started` |
| Timestamps | none | none | none |
| cwd | every event | every event | none (caller supplies) |
| Reported file changes | Write/Edit/NotebookEdit paths (absolute) | `apply_patch` headers (relative to `cwd`) | `file_change.changes[]` `{path, kind}` (absolute) |
| Shell commands | Bash `tool_input.command` | Bash `tool_input.command` | `command_execution.command`, `exit_code`, `status` |
| Tool failure | `PostToolUseFailure` | `tool_response` `Exit code: N` ≠ 0 | `status: failed` |
| Turn end | `Stop` / `StopFailure` | `Stop` / `Interrupt` | `turn.completed`; interrupted = EOF without it |
| Shell deletes reported | no | no | no |
| Content in payloads | file content, original file, stdout | patch bodies, outputs | `aggregated_output`, agent text |

Privacy rule for all three: keep tool name, paths, a truncated redacted command and status
(Claude Bash/Agent: its `tool_input.description` instead when present, redacted, ≤ 120 runes;
a leading `cd <dir> &&` dropped and paths under `cwd` shown relative);
drop file contents, old/new strings, patch bodies and command output at parse time.
