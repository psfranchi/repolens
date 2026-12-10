---
name: pr-review
description: >-
  Output format for a PR or diff review: findings grouped as critical /
  suggestion / nit, each with file:line and a concrete fix. Use when the
  user asks to review a PR, a pull request number, a branch or a diff, asks
  "what do you think of these changes", or when the reviewer agent writes up
  its findings. Not the pre-merge gate: for ship / merge-ready use
  ship-checklist.
---

# PR review format

## Steps

1. Scope the change (PR URL, branch diff, or files).
2. Prefer correctness, tests, contracts, regressions over style.
3. Emit:

```markdown
## Summary
[what the change does — 1–3 sentences]

## Findings
### Critical
- `file:line` — problem — fix direction

### Suggestion
- ...

### Nit
- ... (optional)
```

4. End with **merge recommendation**: approve / request changes / blocked (missing info).

Delegate deep security work to the `security` agent when auth, input, or secrets are in play.
