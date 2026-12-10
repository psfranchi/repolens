---
name: fill-stack-overlay
description: >-
  Detect the app tech stack (language, framework, package manager, test /
  lint / build commands) and generate overlays/<stack>/ from
  overlays/_template, then wire it via the sync. Use right after adopt-base;
  when the AGENTS.md Stack section still says overlay _none_; when an agent
  needs test, lint or build commands and no stack-commands skill exists; or
  when the user says create / fill / wire the stack overlay, set up stack
  commands, or names the app's stack (Laravel, Next.js, Node, Python, Go
  ...).
---

# Fill stack overlay

## Goal

This template ships **no** baked stack overlays. After install, generate one from the **target app** by reading the repo. Prefer discovered facts over generics. Run everything inside the target app.

## Steps

```
Overlay progress:
- [ ] 1. Detect stack id from the target app
- [ ] 2. Copy overlays/_template → overlays/<stack>
- [ ] 3. Discover commands and layout in-repo
- [ ] 4. Fill AGENTS.stack.md, rules/stack.mdc, skills/stack-commands/SKILL.md
- [ ] 5. Copy stack-commands → .agents/skills/stack-commands/
- [ ] 6. Update the AGENTS.md Stack section
- [ ] 7. Run scripts/agentic_sync.py (renders everything) and --check
- [ ] 8. Sanity-check: core agents stay stack-agnostic
```

## 1. Detect stack id

Inspect the target project root (do not invent):

| Evidence | Stack id |
|----------|----------|
| `composer.json` requires `laravel/framework` | `laravel` |
| `artisan` present + PHP app layout | `laravel` (confirm via composer) |
| `next.config.*` + React app | `next` |
| `package.json` only, no Next/Nuxt/etc. | `node` (or ask for a clearer name) |
| `go.mod` | `go` |
| `pyproject.toml` / `manage.py` (Django) | ask or use `django` / `python` |
| Unclear | Ask the user for a short stack id (`myapi`, etc.) |

Use lowercase folder names: `overlays/laravel`, not `overlays/Laravel`. Keep **one** real overlay per app (the sync renders the stack rule only when exactly one exists).

## 2. Scaffold from template

```bash
cp -R overlays/_template "overlays/<stack>"
```

If `overlays/_template` is missing, recreate the three-file slot from `docs/overlay-guide.md`.

## 3. Discover (read, do not guess)

From the target app:

- Manifests and scripts (`composer.json`, `package.json`, Makefile, etc.)
- Test / lint / format / build / serve commands that actually exist
- Source roots, routes/entrypoints, test dirs
- Env pattern (`.env.example`) — **key names only**, never values
- Testing conventions already used in the repo

Example (Laravel): `composer test` / `php artisan test`, `vendor/bin/pint` if present, dev scripts from `composer.json` / `package.json`, layout `app/ routes/ resources/ database/ tests/`. Same idea for any stack: read the project, write the overlay.

## 4. Fill

Keep each overlay file short. Replace every `<placeholder>`. `overlays/<stack>/` is the source of truth.

## 5–7. Wire + sync

1. Copy `overlays/<stack>/skills/stack-commands/` → `.agents/skills/stack-commands/` (replace an older copy).
2. Update root `AGENTS.md` **Stack** section: `Overlay name: \`<stack>\`` and the real paths (`overlays/<stack>/AGENTS.stack.md`, `overlays/<stack>/rules/stack.mdc`, `.agents/skills/stack-commands/`).
3. Run `python3 scripts/agentic_sync.py`, then `python3 scripts/agentic_sync.py --check` (exit 0). The sync:
   - renders `overlays/<stack>/rules/stack.mdc` → `.cursor/rules/90-stack.mdc` (generated; edit the overlay rule, not the copy) and removes an unmodified `90-stack-placeholder.mdc` (an edited one stays, with a warning);
   - renders `stack-commands` into `.claude/skills/` and `.cursor/skills/` (Codex reads `.agents/skills/`);
   - adds `@overlays/<stack>/AGENTS.stack.md` to `CLAUDE.md` (Claude); Codex and Cursor reach the brief through the AGENTS.md Stack section.
   - warns if a hand-written `.cursor/rules/90-stack.mdc` differs from the overlay rule — move those edits into the overlay rule and delete the file.

## Done when

- `overlays/<stack>/` exists and is filled from this repo
- `.agents/skills/stack-commands/` matches the overlay's `skills/stack-commands/`
- `.cursor/rules/90-stack.mdc` is generated from the overlay; `agentic_sync.py --check` exits 0
- AGENTS.md Stack section names the overlay
- Agents can run test/lint from the overlay / stack-commands skill alone
- No other stack's assumptions sit in core agents/rules
