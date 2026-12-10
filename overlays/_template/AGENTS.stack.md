# Stack brief (template)

Replace placeholders after detecting the target app. Keep short.

## Identity

- Stack name: `<stack>`
- Language / runtime: `<e.g. PHP 8.x, Node 20, Go 1.x>`
- Framework: `<detected framework or none>`

## Layout

- App code: `<path>`
- Tests: `<path>`
- Config / env: `<path>` — key names only, never secret values

## Canonical commands

Prefer the `stack-commands` skill. Summary:

| Action | Command |
|--------|---------|
| Test | `<cmd>` |
| Lint / format | `<cmd>` |
| Dev / serve | `<cmd>` |
| Build | `<cmd>` |

## Conventions

- Preferred patterns: …
- Banned / avoid: …
- Testing notes: …

## Wire-up

1. Point root `AGENTS.md` Stack section here
2. **Always** copy `skills/stack-commands/` → `.agents/skills/stack-commands/`
3. Run `python3 scripts/agentic_sync.py`: renders `rules/stack.mdc` → `.cursor/rules/90-stack.mdc`, the skill for every client, and adds this brief to `CLAUDE.md` (overlay path remains source of truth)
