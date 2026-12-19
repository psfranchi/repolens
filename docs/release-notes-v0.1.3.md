# RepoLens v0.1.3

Security fix, sharper git-operation colouring and more accurate agent attribution.

## What's new

**Security: the ingest hook can no longer be stalled.** A crafted command naming a symlink loop
could keep the ingest hook busy past its 5 s timeout, so that tool call went unrecorded. Path
scoping is now bounded (link budget, depth and length limits, a time limit per event), and the
event is always recorded even when scoping stops early.

**Git operations: more destructive commands caught.** Colouring now recognises `checkout <file>`,
`reset <branch>`, `commit --amend` combined with `-s`, `prune`, and commands inside loops, `if`,
`xargs`, `sudo`, `timeout`, `bash -c` or after a heredoc. Words inside commit messages no longer
turn a line red, and when a command both rewrites and discards, discard wins. A tool line colours
the git verb where the command names it, not the same word in its arguments.

**Fairer attribution in other worktrees.** A brief look into a worktree late in an agent's turn no
longer credits your own earlier edits there to the agent: a checkout is tied to the session only
from the start of the command that worked there.

**Safer upgrades.** An older monitor still running while you upgrade keeps events written by the
new version instead of dropping them.

**Focused pane marker.** The selected row of the focused pane is marked `»`, so it stays visible
under `NO_COLOR`.

**Faster long rows.** A multi-file activity row names only the files that fit, then `…`.

## Data

No migrations; the local store is unchanged from v0.1.2.

## Upgrade

Run the [install block](https://github.com/psfranchi/repolens#install-1-minute) from the README
(it now defaults to `VERSION=v0.1.3`), then restart the monitor. `repolens --version` should
print `repolens v0.1.3`.

For everything else (features, security scope, known limits) see the
[v0.1.0 release notes](https://github.com/psfranchi/repolens/blob/main/docs/release-notes-v0.1.0.md).
