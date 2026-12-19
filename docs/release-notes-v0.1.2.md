# RepoLens v0.1.2

Readability and agent-attribution release.

## What's new

**Colour, one meaning per hue.** Agents are violet, commits and git operations that add history
amber, failures red, running work green, agent attribution cyan; directories, versions and detail
are dimmed. Every colour has a text label next to it. Set `NO_COLOR` to get plain text.

**Git operations by effect.** Shell commands an agent runs record their most severe git operation:
plain, history-adding, rewriting or discarding. Rewrites and discards show in red with a
`[rewrite]` or `[discard]` tag. Events stored by older versions are classified when loaded.

**Multi-file save rows.** A save that touches several files counts them and pairs each file with
its version. When the row falls back to base names, it keeps the directories that tell equal
names apart.

**Agent work in other worktrees.** When an agent session reaches a checkout with `cd`, `git -C`
or `git worktree add`, changes there during its turns are credited to it as "during".

**`[new worktree]` label.** A worktree created while RepoLens is watching is labelled
`[new worktree]`, not `[dirty at start]`, and its first content is shown as the baseline it was
created with.

**Cleaner turn rows.** A subagent's hand-back message is folded into the turn as a continuation,
not shown as user input. The provider is no longer repeated on a main agent's turn row.

**Failures stay visible at narrow widths.** A tool line too long for its row cuts its description
and keeps its exit code and failed / interrupted status whole.

## Data

The local store migrates to schema 0004 (migrations 0003 and 0004) automatically on first start.
A backup is taken before migrating and removed once the migrated store passes its integrity check;
if the check fails, the backup is kept and its path is printed.

## Upgrade

Run the [install block](https://github.com/psfranchi/repolens#install-1-minute) from the README
(it now defaults to `VERSION=v0.1.2`), then restart the monitor. `repolens --version` should
print `repolens v0.1.2`.

For everything else (features, security scope, known limits) see the
[v0.1.0 release notes](https://github.com/psfranchi/repolens/blob/main/docs/release-notes-v0.1.0.md).
