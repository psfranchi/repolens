# RepoLens v0.1.5

Back to live sooner.

## What's new

**Auto-resume after 8 s.** An implicit pause (moving off the newest row, coming back from a
commit with `t`) now ends after 8 s instead of 15 s; the header still counts down.

**Only moving in the list restarts the countdown.** `↑↓`/`jk` and `space` in the timeline restart
it; other keys (`tab`, the `1`–`4` filters, `?`, esc, moving in the projects pane) no longer hold
the pause. A pause made with `f` still lasts until you press `f`.

## Data

No migrations; the local store is unchanged from v0.1.4.

## Upgrade

Run the [install block](https://github.com/psfranchi/repolens#install-1-minute) from the README
(it now defaults to `VERSION=v0.1.5`), then restart the monitor. `repolens --version` should
print `repolens v0.1.5`.

For everything else (features, security scope, known limits) see the
[v0.1.0 release notes](https://github.com/psfranchi/repolens/blob/main/docs/release-notes-v0.1.0.md).
