-- 0004_git_ops: the git operation a shell tool call ran (verb from a fixed
-- vocabulary, class by effect: plain, history, rewrite, discard), read from
-- the raw command at parse time. Additive. NULL on events recorded before:
-- their stored summary is classified when they load ('' = none).

ALTER TABLE agent_events ADD COLUMN git_verb TEXT;
ALTER TABLE agent_events ADD COLUMN git_class TEXT;
