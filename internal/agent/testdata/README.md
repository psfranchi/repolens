# internal/agent fixtures

One hook payload (or exec event) per line, sanitized: checkout `/work/repo`, home `~`,
placeholder prompts and assistant text.

| File | Source |
|------|--------|
| `claude-session.jsonl` | Real Claude Code 2.1.341 hooks: Write, `rm`, background subagent, task-notification, SessionEnd |
| `claude-tools.jsonl` | Real Claude Code 2.1.341 hooks: Read, Edit, PostToolUseFailure (Bash, Read), NotebookEdit, StopFailure |
| `codex-hooks.synthetic.jsonl` | **Synthetic**: built from the Codex 0.175 hooks docs. Replace with a real capture once the user has trusted the hooks (`/hooks`) in a scratch repo |
| `codex-exec-{readonly,write,interrupted}.jsonl` | Real `codex exec --json` 0.172 streams (docs/research/codex-exec-jsonl.md) |
| `malformed.jsonl` | Lines every parser must turn into unknown events without failing |
