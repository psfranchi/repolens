-- 0005_models: which models agent work ran on. A tool call that called a
-- model on this machine (local_provider from a fixed vocabulary, 'ollama';
-- local_model the literal model name it named, else NULL), read from the
-- raw command or tool name at parse time; and the model each session and
-- turn ran on, when the provider says. Names only: never prompts, request
-- bodies or URLs. Additive; NULL on everything recorded before.

ALTER TABLE agent_events ADD COLUMN local_provider TEXT;
ALTER TABLE agent_events ADD COLUMN local_model TEXT;
ALTER TABLE sessions ADD COLUMN model TEXT;
ALTER TABLE turns ADD COLUMN model TEXT;
