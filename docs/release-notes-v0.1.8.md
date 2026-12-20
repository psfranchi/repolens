# RepoLens v0.1.8

A long-running monitor stays fast.

## Fix

**The monitor no longer slows down over hours.** With many worktrees, a monitor left running for
hours got slower and slower and could burn more than a full CPU core. Each worktree's "new"
counter rescanned the whole event history for every unseen event, on every redraw (once a
second and on every event). It now counts them in one pass over the unseen set. Measured with
40 worktrees, one redraw at 800 unseen events went from 175 ms to 5 ms, and at 3000 unseen
events from about 2.4 s to about 10 ms.

## Data

No data or migration changes.

## Upgrade

Run the [install block](https://github.com/psfranchi/repolens#install-1-minute) from the README
(its default is now `VERSION=v0.1.8`), then restart the monitor. `repolens --version` should
print `repolens v0.1.8`.

For everything else (features, security scope, known limits), see the
[v0.1.0 release notes](https://github.com/psfranchi/repolens/blob/main/docs/release-notes-v0.1.0.md).
