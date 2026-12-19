# RepoLens v0.1.4

Live monitoring never silently stops.

## What's new

**Live or paused, always shown.** The timeline header shows `● LIVE`, or `⏸ PAUSED` with the
number of new events held.

**Pauses end by themselves.** Moving off the newest row pauses; after 15 s without a key press
the monitor goes live again (the header counts down). Esc from a detail screen returns to live,
and `↑` or `g` back to the newest row resumes. Expanding the newest row keeps following.

**Only `f` pauses for good.** A pause made with `f` stays until you press `f` again; the header
shows `f resume`.

**Automatic resumes stay where you are.** Going live again by itself keeps the worktree you are
looking at and moves to its newest row; new events in other worktrees stay counted in the
overview. Only `f` jumps to the newest event anywhere.

## Data

No migrations; the local store is unchanged from v0.1.3.

## Upgrade

Run the [install block](https://github.com/psfranchi/repolens#install-1-minute) from the README
(it now defaults to `VERSION=v0.1.4`), then restart the monitor. `repolens --version` should
print `repolens v0.1.4`.

For everything else (features, security scope, known limits) see the
[v0.1.0 release notes](https://github.com/psfranchi/repolens/blob/main/docs/release-notes-v0.1.0.md).
