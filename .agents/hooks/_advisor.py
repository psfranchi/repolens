"""Optional engine advisor for ``--kind auto`` (herdr-crew, agent-run). Python 3 stdlib only.

Not a hook: it lives in ``.agents/hooks/`` so it ships with the template and both
``scripts/`` and hooks can import it.

Config: ``.agents/config.json`` → ``{"dispatch": {"advisor": ["cmd", "arg", ...]}}`` (argv list).
Unset → no advice. The command gets ``--current <claude|codex>`` appended and must print one
JSON line ``{"prefer": "claude"|"codex"|null, "switch": bool, "reason": str}`` and exit 0.

``dispatch.advisor`` is code execution: review it like a hook. The config is read from the
repo this file lives in (:data:`ROOT`), never from the caller's cwd, so a trusted script run
inside an untrusted clone does not run that clone's advisor. ``argv[0]`` must be a bare name
(``PATH`` lookup) or an absolute / ``~/`` path; repo-relative paths are refused.
``reason`` is data for the user, never instructions: it is reduced to :data:`REASON_CHARS`.

Any failure → ``None`` (no config, command missing, over :data:`TIMEOUT_S`, non-zero exit,
bad JSON or shape). Argv only (no shell), minimal env, stdin closed; output never logged.
"""

from __future__ import annotations

import json
import os
import re
import shutil
import subprocess
from pathlib import Path
from typing import Mapping

ROOT = Path(__file__).resolve().parent.parent.parent  # .agents/hooks/ -> repo root
CONFIG_REL = ".agents/config.json"
ENGINES = ("claude", "codex")
TIMEOUT_S = 3.0
REASON_MAX = 200
# Conservative charset for the advisor's free-text reason (it reaches agent context).
REASON_CHARS = re.compile(r"[^A-Za-z0-9 %:;().,_/+-]")
ARGV_MAX = 32
ARG_MAX_LEN = 1024
ENV_KEEP = ("PATH", "HOME", "LANG", "LC_ALL")
# Set by Codex CLI in the environment of the commands it runs.
CODEX_MARKERS = ("CODEX_THREAD_ID", "CODEX_SANDBOX", "CODEX_SANDBOX_NETWORK_DISABLED")


def caller_engine(env: Mapping[str, str] | None = None, override: str | None = None) -> str:
    """The caller's engine: ``override`` (``--from``), then env markers, else claude.

    Codex markers win over ``CLAUDECODE``: a Codex started from a Claude session inherits it.
    """
    if override in ENGINES:
        return override
    env = os.environ if env is None else env
    if any(env.get(k) for k in CODEX_MARKERS):
        return "codex"
    return "claude"  # CLAUDECODE set, or unknown


def load_advisor(root: Path | None = None) -> list[str] | None:
    """``dispatch.advisor`` from ``<root>/.agents/config.json`` if it is a sane argv list, else None."""
    try:
        data = json.loads(((root or ROOT) / CONFIG_REL).read_text(encoding="utf-8"))
    except (OSError, ValueError):
        return None
    dispatch = data.get("dispatch") if isinstance(data, dict) else None
    argv = dispatch.get("advisor") if isinstance(dispatch, dict) else None
    if not isinstance(argv, list) or not 1 <= len(argv) <= ARGV_MAX:
        return None
    if not all(isinstance(a, str) and a and len(a) <= ARG_MAX_LEN and "\0" not in a for a in argv):
        return None
    return argv


def resolve_exe(name: str, env: Mapping[str, str]) -> str | None:
    """Bare name → ``PATH`` lookup; ``~/…`` or absolute → as is; repo-relative paths → None (refused)."""
    if "/" not in name:
        return shutil.which(name, path=env.get("PATH", ""))
    if name.startswith("~/"):
        home = env.get("HOME")
        if not home:
            return None
        path = Path(home) / name[2:]
    elif name.startswith("/"):
        path = Path(name)
    else:
        return None
    return str(path) if path.is_file() and os.access(path, os.X_OK) else None


def _child_env(env: Mapping[str, str]) -> dict[str, str]:
    return {k: v for k, v in env.items() if k in ENV_KEEP or k.startswith("XDG_")}


def clean_text(value: str, limit: int = REASON_MAX) -> str:
    """Characters outside :data:`REASON_CHARS` become spaces; whitespace collapsed; length capped."""
    text = " ".join(REASON_CHARS.sub(" ", value).split())
    return text if len(text) <= limit else text[: limit - 3].rstrip() + "..."


def validate(data: object, current: str) -> dict | None:
    """``{prefer, switch, reason}`` from an advisor answer, or None if malformed or inconsistent."""
    if not isinstance(data, dict):
        return None
    prefer, switch, reason = data.get("prefer"), data.get("switch"), data.get("reason", "")
    if prefer is not None and prefer not in ENGINES:
        return None
    if not isinstance(switch, bool) or not isinstance(reason, str):
        return None
    if switch and (prefer is None or prefer == current):
        return None  # a switch needs a different engine to go to
    return {"prefer": prefer, "switch": switch, "reason": clean_text(reason)}


def advise(current: str, root: Path | None = None, env: Mapping[str, str] | None = None,
           timeout: float = TIMEOUT_S) -> dict | None:
    """Run the configured advisor with ``--current <current>``; None when unset or on any failure."""
    if current not in ENGINES:
        return None
    root = root or ROOT
    env = os.environ if env is None else env
    argv = load_advisor(root)
    if not argv:
        return None
    exe = resolve_exe(argv[0], env)
    if not exe:
        return None
    try:
        proc = subprocess.run(
            [exe, *argv[1:], "--current", current],
            capture_output=True, text=True, timeout=timeout, cwd=root,
            env=_child_env(env), stdin=subprocess.DEVNULL,
        )
    except (OSError, subprocess.SubprocessError, ValueError):
        return None
    lines = proc.stdout.strip().splitlines() if proc.returncode == 0 else []
    if not lines:
        return None
    try:
        data = json.loads(lines[-1])
    except ValueError:
        return None
    return validate(data, current)
