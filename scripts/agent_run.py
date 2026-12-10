"""agent-run: run one role agent headless (no herdr pane), on Claude or Codex.

Library behind ``scripts/agent-run``. Python 3 stdlib only. ``--kind`` defaults to the caller's
engine. ``--kind auto`` asks the configured advisor (``dispatch.advisor`` in this template's
``.agents/config.json``, never the cwd's; see ``.agents/hooks/_advisor.py``): it switches engines
only for read-only roles; for a write role it keeps the caller's engine and prints the suggestion
for the user to confirm with ``--kind <engine>``.

- codex:  ``codex exec -s read-only|workspace-write -`` (sandbox by the role's ``readonly``
  flag, as in herdr-crew), prompt = role brief + task on stdin; inside this repo or its
  worktrees also per-invocation trust flags (``codex_trust``; opt out AGENTIC_CODEX_TRUST=off);
  then it runs in the verified toplevel with every ``GIT_*`` variable removed, the environment
  the trust guard checked under
- claude: ``claude -p --agent <role> [--permission-mode acceptEdits]`` (write roles only),
  task on stdin

The task never goes on the command line, so it cannot be parsed as engine flags; a task starting
with ``-`` is refused as well. Runs in the repo root with ``AGENTIC_ROLE=<role>``; the engine env
markers (``CLAUDECODE``, ``CODEX_*``) are removed so the child detects its own engine and Claude
does not refuse a nested session. Exit code: the agent's, or 2 on usage errors.
"""

from __future__ import annotations

import argparse
import os
import shlex
import subprocess
import sys
from pathlib import Path
from typing import TextIO

sys.path.insert(0, str(Path(__file__).resolve().parent))
from herdr_crew import (  # noqa: E402
    CODEX_MARKERS,
    EXIT_USAGE,
    KIND_CHOICES,
    KINDS,
    CrewError,
    caller_engine,
    codex_trust,
    git_free_env,
    load_role,
    resolve_kind,
    role_instructions,
)

ENGINE_MARKERS = ("CLAUDECODE", *CODEX_MARKERS)


def build_command(kind: str, role: str, readonly: bool, task: str,
                  trust: "list | None" = None) -> "tuple[list, str]":
    """``(argv, stdin text)``. The prompt goes on stdin only, never in argv. ``trust``: extra
    Codex trust flags from ``codex_trust`` (ignored for Claude)."""
    if kind == "claude":
        argv = ["claude", "-p", "--agent", role]
        if not readonly:
            argv += ["--permission-mode", "acceptEdits"]  # print mode would deny every edit otherwise
        return argv, task
    sandbox = "read-only" if readonly else "workspace-write"
    return ["codex", "exec", "-s", sandbox, *(trust or []), "-"], f"{role_instructions(role)}\n\n{task}"


def child_env(env: dict, role: str) -> dict:
    out = {k: v for k, v in env.items() if k not in ENGINE_MARKERS}
    out["AGENTIC_ROLE"] = role
    return out


def repo_root(cwd: Path) -> Path:
    try:
        p = subprocess.run(["git", "rev-parse", "--show-toplevel"], cwd=cwd,
                           env=git_free_env(dict(os.environ)), capture_output=True, text=True,
                           timeout=10)
        if p.returncode == 0 and p.stdout.strip():
            return Path(p.stdout.strip())
    except (OSError, subprocess.TimeoutExpired):
        pass
    return cwd


def build_parser() -> argparse.ArgumentParser:
    p = argparse.ArgumentParser(prog="agent-run", description="Run one role agent headless on Claude or Codex.")
    p.add_argument("role")
    p.add_argument("--kind", choices=KIND_CHOICES,
                   help="engine (default: the caller's); auto = ask the configured advisor (dispatch.advisor), "
                        "which switches read-only roles only")
    p.add_argument("--from", dest="from_engine", choices=KINDS,
                   help="engine of the caller: the default kind and the base for --kind auto "
                        "(default: detected from env, else claude)")
    p.add_argument("--task", required=True)
    p.add_argument("--dry-run", action="store_true", help="print the command, run nothing")
    return p


def main(argv: "list | None" = None, env: "dict | None" = None, cwd: "Path | None" = None,
         out: TextIO = sys.stdout, err: TextIO = sys.stderr) -> int:
    try:
        a = build_parser().parse_args(sys.argv[1:] if argv is None else argv)
    except SystemExit as e:
        return int(e.code or 0)
    if not a.task.strip() or a.task.lstrip().startswith("-"):
        print("agent-run: --task must be non-empty and must not start with '-'", file=err)
        return EXIT_USAGE
    env = dict(os.environ if env is None else env)
    root = repo_root(Path(cwd or os.getcwd()))

    def say(msg: str) -> None:
        print(msg, file=out)

    try:
        readonly = load_role(root, a.role)
    except CrewError as e:
        print(f"agent-run: {e}", file=err)
        return EXIT_USAGE
    if a.kind:
        kind, _ = resolve_kind(a.kind, env, a.from_engine, say, readonly)
    else:  # default: the caller's engine, no advisor call
        kind = caller_engine(env, a.from_engine)
    run_env = child_env(env, a.role)
    trust: list = []
    if kind == "codex":
        trust, top = codex_trust(root, env, say)
        run_env = git_free_env(run_env)  # the guard's git calls ran without GIT_* too
        root = top or root
    argv_out, prompt = build_command(kind, a.role, readonly, a.task, trust)
    if a.dry_run:
        say(f"# dry-run (cwd {root}, AGENTIC_ROLE={a.role})")
        say(f"{shlex.join(argv_out)} <<'PROMPT'")
        say(prompt)
        say("PROMPT")
        return 0
    out.flush()
    try:
        return subprocess.run(argv_out, cwd=root, env=run_env, input=prompt,
                              text=True).returncode
    except FileNotFoundError:
        print(f"agent-run: `{argv_out[0]}` not found on PATH", file=err)
        return EXIT_USAGE
