# M1 hallway usability test

Goal (milestone 1 gate, `docs/execution-plan.md`): five developers each **identify the active
project, open the relevant hunk, and say whether it was committed**. Target: 4 of 5 complete all
three unassisted within one minute. Fix misleading labels before adding collectors.

The prototype runs on fixed scenario data only (no Git, no files are read).

## Setup (facilitator)

```bash
go build -o bin/repolens ./cmd/repolens
./bin/repolens --speed 0          # scripted events only when you press "."
```

- Run once in a normal terminal (≥ 100 columns: split view) and once in a narrow tmux pane
  (`tmux split-window -h -l 70`: single list with drill-down). Alternate between participants.
- `--clock 2026-12-10T14:20` (default) fixes "now" so every participant sees the same elapsed
  times. `--speed 1` plays the two scripted events in real time (30 s and 45 s after start).
- Do not explain the screen. Say only: "This shows what changed in your repositories while you
  were away."

## Tasks

Start a stopwatch when the participant first looks at the screen. Ask, in order:

1. **"What happened while you were away?"** — then: "Which project is the active one?"
   Expected: `api`, worktree `feat/rate-limit` (`[active]`, `3 to review`, `9m ago`).
2. **"What would you open first?"** — ask them to open the change to `bucket.go` and show the
   hunk that changed `Take`. Expected path: select `feat/rate-limit` → `enter` → `save×6 …bucket.go`
   → `enter`.
3. **"Has it been committed?"** Expected: no — the diff heading shows `[not committed]` and
   compares `HEAD 9f8e7d6 → observed 14:08:50`.

Follow-up (after the timed part, not scored): while the participant is in the diff, press `.`
twice. Ask: "Did anything change?" (The diff must not move; the status bar shows `2 new`.)
Then `esc` back and ask what is new (web `[unseen commit]`, api `[1 new]`). Ask them to open the
web commit and to mark `bucket.go` v1 reviewed; check they notice v2 is still unread.

## Timing sheet

| # | Participant (initials, role) | Terminal (wide / tmux) | T1 active project (s) | T2 hunk opened (s) | T3 committed? answer + (s) | All 3 < 60 s unassisted? | Notes |
|---|---|---|---|---|---|---|---|
| 1 | | | | | | | |
| 2 | | | | | | | |
| 3 | | | | | | | |
| 4 | | | | | | | |
| 5 | | | | | | | |

Result: ___ / 5 passed (target ≥ 4).

## First wrong turn log

Record the **first** wrong key or wrong interpretation per participant; it shows which label
misled them.

| # | Task | What they did / said | What they expected to see | Label or key involved |
|---|---|---|---|---|
| 1 | | | | |
| 2 | | | | |
| 3 | | | | |
| 4 | | | | |
| 5 | | | | |

## Comparison with existing workflow

Ask each participant: "How do you find this out today?" (e.g. `git status` in each repo, IDE
source control panel, agent transcript). Note it here; it calibrates whether the prototype saves
time.

## After the sessions

- List labels that misled two or more participants and change them before milestone 2.
- Record terminal sizes used and any rendering problems (cut labels, wrapped paths).
