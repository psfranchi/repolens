# internal/agent fixtures

One hook payload (or exec event) per line, sanitized: checkout `/work/repo`, home `~`,
placeholder prompts and assistant text.

| File | Source |
|------|--------|
| `claude-session.jsonl` | Real Claude Code 2.1.341 hooks: Write, `rm`, background subagent, task-notification, SessionEnd |
| `claude-tools.jsonl` | Real Claude Code 2.1.341 hooks: Read, Edit, PostToolUseFailure (Bash, Read), NotebookEdit, StopFailure |
| `codex-hooks.jsonl` | Real Codex 0.175 hooks (trusted project, `codex exec`): apply_patch add + update, `rm`, Stop, two SessionEnds. Doc-only shapes are inline in `TestParseCodexHookDocShapes` |
| `codex-exec-hooks-run.jsonl` | The `codex exec --json` 0.175 stream of the same run (thread_id = the hooks' session_id) |
| `codex-exec-{readonly,write,interrupted}.jsonl` | Real `codex exec --json` 0.172 streams (docs/research/codex-exec-jsonl.md) |
| `claude-transcript.jsonl` | Real-shaped (synthetic, sanitized) Claude Code session transcript lines: a model switch (`/model`), a subagent (`isSidechain`) message, a `<synthetic>` message; only `message.model` is ever read (TranscriptModel) |
| `malformed.jsonl` | Lines every parser must turn into unknown events without failing |
