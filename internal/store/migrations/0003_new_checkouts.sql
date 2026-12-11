-- 0003_new_checkouts: a checkout first seen while its repository was
-- already monitored (a worktree created since) is "new": its initial
-- content is the baseline it was created with, not work left from before.
-- Additive: other rows keep their meaning.

ALTER TABLE worktrees ADD COLUMN new_checkout INTEGER NOT NULL DEFAULT 0 CHECK (new_checkout IN (0, 1));

-- Backfill: a checkout whose first monitored run came after its
-- repository's first monitored run was created in between.
UPDATE worktrees SET new_checkout = 1
WHERE (SELECT min(c.run_id) FROM coverage c WHERE c.worktree_id = worktrees.id) >
	(SELECT min(c.run_id) FROM coverage c JOIN worktrees o ON o.id = c.worktree_id WHERE o.repo_id = worktrees.repo_id);
