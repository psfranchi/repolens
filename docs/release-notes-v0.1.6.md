# RepoLens v0.1.6

Your selected row stays put. No more pause or countdown.

## What's new

**Live depends on where your cursor is.** On the newest row the timeline is live (`● LIVE`): new
rows arrive at the top and the cursor moves to each one. On any other row, the row you selected
never moves. It keeps the same screen line, and new rows above it are counted in the header as
`↑ N new · g newest`. The pause state, the 8 s auto-resume and the `f` pause are gone.

**Back to the newest row.** `g`/`home`, `f`, or `↑` onto the top row go to the newest row and
mark its new rows seen. In the projects pane, `f` still jumps to the newest new event in any
worktree. Whenever you are off the newest row, the hint bar starts with `g newest`.

**Esc keeps your row.** After a diff, commit, agent turn or help screen, esc returns to the row
you had selected, even if newer rows arrived while you were reading. They show as `↑ N new`.

**Paging.** `pgup`/`pgdn` (or `ctrl+u`/`ctrl+d`) move a page at a time. `G`/`end` go to the
oldest row.

## Data

No migrations. The local store is the same as in v0.1.5.

## Upgrade

Run the [install block](https://github.com/psfranchi/repolens#install-1-minute) from the README
(its default is now `VERSION=v0.1.6`), then restart the monitor. `repolens --version` should
print `repolens v0.1.6`.

For everything else (features, security scope, known limits), see the
[v0.1.0 release notes](https://github.com/psfranchi/repolens/blob/main/docs/release-notes-v0.1.0.md).
