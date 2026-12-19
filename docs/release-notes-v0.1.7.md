# RepoLens v0.1.7

See which models your agents run on, including local ones.

## What's new

**Local model calls are tagged and counted.** When an agent calls a model on your machine, its
tool line says so: `Bash [ollama qwen3:8b] ollama run qwen3:8b …`. This covers `ollama
run|chat|generate`, `curl`/`wget`/HTTPie requests to Ollama on `localhost:11434`, and tools of
an MCP server named for Ollama. Turn rows count these calls (`· 2 local`), and the turn screen
lists them. Only the provider and the model name are kept. The prompt, the request body and the
URL are never stored; the call's summary keeps only its shape (`curl ollama /api/chat llama3.2 …`).

**Turn rows show the session model.** Rows read `claude (sonnet-4-5) · turn 3` or
`codex (gpt-5.2) · turn 1`; other names show as they are (`qwen3:32b`). Codex hooks name the
model on every event. For Claude, ingest reads the model at each `Stop` from the end of the
session transcript (at most 256 KiB, the `model` field only), so a `/model` switch shows from
the next turn. The turn screen shows the full model name. In narrow panes the model is dropped
before the counts.

## Data

Migration 0005 runs automatically at the first start. It adds four nullable columns (the model
of each session and turn, the local model call of each tool call). Before migrating, the
database is backed up to `repolens.db.bak-v4`. The backup is deleted once the migrated database
passes an integrity check, and kept if the check fails. Turns recorded before have no model.

## Upgrade

Run the [install block](https://github.com/psfranchi/repolens#install-1-minute) from the README
(its default is now `VERSION=v0.1.7`), then restart the monitor. `repolens --version` should
print `repolens v0.1.7`.

For everything else (features, security scope, known limits), see the
[v0.1.0 release notes](https://github.com/psfranchi/repolens/blob/main/docs/release-notes-v0.1.0.md).
