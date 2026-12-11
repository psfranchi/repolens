# RepoLens v0.1.1

Bug-fix release.

## Fix

**Backfilled history survives a restart.** When a checkout is enrolled, RepoLens backfills its
recent commits into the local history. On the next start, history is restored only for the last
14 days, and that window also dropped backfilled commits older than 14 days, so they disappeared
from the timeline after the first restart. The enrollment backfill is now always restored,
whatever its commit age.

## Who is affected

Anyone on v0.1.0 who enrolled a checkout with commits older than 14 days. No data was lost: the
commits were still in the local store and reappear once you run v0.1.1.

## Upgrade

Run the [install block](https://github.com/psfranchi/repolens#install-1-minute) from the README
(it now defaults to `VERSION=v0.1.1`), then restart the monitor. `repolens --version` should
print `repolens v0.1.1`.

For everything else (features, security scope, known limits) see the
[v0.1.0 release notes](https://github.com/psfranchi/repolens/blob/main/docs/release-notes-v0.1.0.md).
