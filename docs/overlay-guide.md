# Overlay guide

Overlays hold **stack-specific** facts generated **from the target app**. This template does not ship filled overlays (no Laravel/Next pack included).

## Slot layout

```
overlays/_template/                 # empty instructions only — copy this
overlays/<stack>/                   # created later by fill-stack-overlay
  AGENTS.stack.md
  rules/
    stack.mdc                       # → .cursor/rules/90-stack.mdc (rendered by the sync)
  skills/
    stack-commands/SKILL.md
```

## When to create an overlay

After `adopt-base` (or whenever the app has no `90-stack.mdc` yet):

1. Open the **app** repo (not only this template).
2. Run skill **`fill-stack-overlay`**.
3. It detects the stack (e.g. Laravel via `composer.json`), copies `_template` → `overlays/<stack>/`, fills commands/layout from the repo, and wires rules.

## What belongs in an overlay

- Language/framework and layout paths
- Canonical commands: test, lint/format, build, migrate, serve
- Preferred / banned patterns for **this** repo
- Auth, env, testing conventions (names only for secrets)

## What does not belong

- Role definitions — `.agents/agents/`
- Global SDLC / safety — `AGENTS.md`
- Hard-coded facts about some other project you once used

## Manual fallback

```bash
cp -R overlays/_template overlays/<stack>
# edit the three files, then:
# Required — agents read skills from .agents/skills (rendered to every client by the sync):
cp -R overlays/<stack>/skills/stack-commands .agents/skills/stack-commands
python3 scripts/agentic_sync.py
```

The sync renders `rules/stack.mdc` → `.cursor/rules/90-stack.mdc` (only while exactly one real overlay exists), removes an unmodified `90-stack-placeholder.mdc`, and adds `@overlays/<stack>/AGENTS.stack.md` to `CLAUDE.md`. Edit the overlay rule, never `90-stack.mdc`.

Update `AGENTS.md` **Stack** section to match (point at both overlay source and `.agents/skills/stack-commands/`).
