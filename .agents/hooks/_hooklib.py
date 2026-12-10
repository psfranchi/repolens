"""Shared patterns and per-client I/O adapters for the agentic_base hooks.

Python 3 stdlib only. Clients:

- ``cursor``: Cursor hooks (``beforeShellExecution`` / ``preToolUse`` /
  ``beforeSubmitPrompt``). Output is always one JSON object.
- ``claude``: Claude Code hooks (``PreToolUse`` / ``UserPromptSubmit``).
  Allow = exit 0 with no output.
- ``codex``: Codex CLI hooks (Claude-compatible schema). PreToolUse supports
  only ``permissionDecision: deny`` (``allow`` / ``ask`` are rejected by
  codex 0.172), so ``ask`` degrades to ``deny`` with a "needs user
  confirmation" reason. ``SessionStart`` accepts
  ``hookSpecificOutput.additionalContext`` (same shape as Claude).
"""

from __future__ import annotations

import argparse
import json
import re
import sys
from pathlib import Path
from typing import Any, NoReturn

CLIENTS = ("cursor", "claude", "codex")

# --- Per-app config (.agents/config.json) -------------------------------------

ROOT = Path(__file__).resolve().parent.parent.parent  # .agents/hooks/ -> repo root
CONFIG_REL = ".agents/config.json"
# Allowed values per key; the first one is the default.
CONFIG_CHOICES = {
    "attribution": ("off", "keep"),
    "commit_guard": ("on", "off"),
    # RepoLens-local addition (not in agentic_base): "allow" lets agents run a plain
    # `git push`; force / mirror / delete pushes stay denied. Re-apply after an adopt-base upgrade.
    "push": ("deny", "allow"),
}


def load_config(root: Path | None = None) -> dict[str, str]:
    """Read ``<root>/.agents/config.json``; any error or unknown value → defaults."""
    config = {key: choices[0] for key, choices in CONFIG_CHOICES.items()}
    try:
        data = json.loads(((root or ROOT) / CONFIG_REL).read_text(encoding="utf-8"))
    except (OSError, ValueError):
        return config
    if isinstance(data, dict):
        for key, choices in CONFIG_CHOICES.items():
            if data.get(key) in choices:
                config[key] = data[key]
    return config


# --- Secret patterns (high-confidence only) ---------------------------------

SECRET_PATTERNS: list[re.Pattern[str]] = [
    re.compile(r"AKIA[0-9A-Z]{16}"),
    re.compile(r"-----BEGIN(?: RSA| OPENSSH| EC)? PRIVATE KEY-----"),
    re.compile(r"-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----"),
    re.compile(r"-----BEGIN [A-Z0-9][A-Z0-9 \-]{2,40}-----"),
    re.compile(r"\bghp_[A-Za-z0-9]{20,}"),
    re.compile(r"\bgho_[A-Za-z0-9]{20,}"),
    re.compile(r"\bgithub_pat_[A-Za-z0-9_]{20,}"),
    re.compile(r"\bxox[baprs]-[A-Za-z0-9-]{10,}"),
    re.compile(
        r"api[_-]?key\s*[:=]\s*['\"]?[A-Za-z0-9_\-]{20,}",
        re.IGNORECASE,
    ),
]

# user:pass@host in URLs; local dev hosts are exempt (e.g. postgres://u:p@localhost/db).
URL_CREDENTIALS = re.compile(r"://[^\s:/@]+:[^\s@]+@([^\s/:?#]+)")
LOCAL_HOSTS = frozenset({"localhost", "127.0.0.1"})


def has_secret(text: str) -> bool:
    for pat in SECRET_PATTERNS:
        if pat.search(text):
            return True
    return any(
        m.group(1).lower() not in LOCAL_HOSTS for m in URL_CREDENTIALS.finditer(text)
    )


def collect_strings(value: Any, out: list[str], depth: int = 0) -> None:
    """Collect every string in a JSON value, descending into nested JSON strings."""
    if depth > 8:
        return
    if isinstance(value, str):
        out.append(value)
        s = value.strip()
        if s and s[0] in "{[":
            try:
                collect_strings(json.loads(s), out, depth + 1)
            except json.JSONDecodeError:
                pass
        return
    if isinstance(value, dict):
        for v in value.values():
            collect_strings(v, out, depth + 1)
        return
    if isinstance(value, list):
        for item in value:
            collect_strings(item, out, depth + 1)


# --- Dangerous git rules -----------------------------------------------------

def normalize_command(command: str) -> str:
    return " ".join(command.strip().split())


# Heredoc operator (not a ``<<<`` here-string): ``<<WORD``, ``<<-'WORD'``, ``<<~"WORD"``.
HEREDOC_OP = re.compile(r"(?<!<)<<([-~]?)\s*(['\"]?)([A-Za-z_][A-Za-z0-9_.-]*)\2")
# A shell reading its script from stdin (``bash <<EOF``): the heredoc body is code.
SHELL_STDIN = re.compile(
    r"(?:^|[;&|(]\s*)(?:sudo\s+)?(?:\S*/)?(?:ba|z|da|k)?sh\b(?![^<]*\s-c\b)[^<]*$"
)
# Quoted payloads executed as code: ``bash -c "…"``, ``sh -lc '…'``, ``eval "…"``.
SHELL_PAYLOAD = re.compile(
    r"(?:(?:\S*/)?(?:ba|z|da|k)?sh(?:\s+-[A-Za-z]+)*?\s+-[A-Za-z]*c[A-Za-z]*|\beval)\s+\x00(\d+)\x00"
)
# Shell metacharacters neutralised inside quoted text so it cannot look like a separator.
_META = str.maketrans({c: " " for c in ";&|()`$<>{}\n"})
MAX_DEPTH = 4


def _strip_heredocs(command: str, payloads: list[str]) -> str:
    """Drop heredoc bodies; bodies fed to a shell (``bash <<EOF``) go to ``payloads``."""
    out: list[str] = []
    pending: list[tuple[str, bool, bool]] = []  # (terminator, strip tabs, is code)
    body: list[str] = []
    for line in command.split("\n"):
        if pending:
            term, dash, code = pending[0]
            if (line.lstrip("\t") if dash else line).rstrip() == term:
                if code:
                    payloads.append("\n".join(body))
                body = []
                pending.pop(0)
            else:
                body.append(line)
            continue
        out.append(line)
        for m in HEREDOC_OP.finditer(line):
            code = bool(SHELL_STDIN.search(line[: m.start()]))
            pending.append((m.group(3), m.group(1) == "-", code))
    if pending and pending[0][2]:
        payloads.append("\n".join(body))  # unterminated: bash runs it to EOF
    return "\n".join(out)


def _mask_quotes(command: str, payloads: list[str]) -> str:
    """Replace quoted strings with inert text; collect payloads that still execute.

    Single/double-quoted contents keep their words (so ``git reset '--hard'`` still
    matches) but lose metacharacters, so ``echo "a; git push"`` has no command
    position for ``git``. Command substitutions inside double quotes and
    ``bash -c`` / ``eval`` payloads are collected for a re-scan.
    """
    quoted: list[str] = []
    out: list[str] = []
    i, n = 0, len(command)
    while i < n:
        ch = command[i]
        if ch == "\\" and i + 1 < n:
            out.append(" " if command[i + 1] == "\n" else command[i + 1])
            i += 2
            continue
        if ch in "'\"":
            j = i + 1
            buf: list[str] = []
            while j < n and command[j] != ch:
                if ch == '"' and command[j] == "\\" and j + 1 < n:
                    buf.append(command[j + 1])
                    j += 2
                    continue
                buf.append(command[j])
                j += 1
            text = "".join(buf)
            if ch == '"':
                payloads.extend(re.findall(r"\$\(([^()]*)\)", text))
                payloads.extend(re.findall(r"`([^`]*)`", text))
            quoted.append(text)
            out.append(f"\x00{len(quoted) - 1}\x00")
            i = j + 1
            continue
        out.append(ch)
        i += 1
    skeleton = "".join(out)
    for m in SHELL_PAYLOAD.finditer(skeleton):
        payloads.append(quoted[int(m.group(1))])
    return re.sub(r"\x00(\d+)\x00", lambda m: quoted[int(m.group(1))].translate(_META), skeleton)


def command_skeletons(command: str, depth: int = 0) -> list[str]:
    """Lower-cased shell text to match git rules against: the command itself with
    heredoc bodies and quoted text neutralised, plus every nested payload that a
    shell would still execute (``bash -c``, ``eval``, ``$(…)`` in quotes, ``bash <<EOF``)."""
    payloads: list[str] = []
    text = _strip_heredocs(command.replace("\r\n", "\n"), payloads)
    skeleton = _mask_quotes(text, payloads)
    # Newlines separate commands; keep them as ';' then collapse whitespace.
    result = [normalize_command(skeleton.replace("\n", " ; ")).lower()]
    if depth < MAX_DEPTH:
        for payload in payloads:
            result.extend(command_skeletons(payload, depth + 1))
    return result


# ``git`` at a command position: start, or after ; & | ( { $( backtick or newline
# (newlines become ';'), optionally behind env assignments / wrappers.
_CMD_POS = (
    r"(?:^|[;&|({`])\s*"
    r"(?:(?:[a-z_][a-z0-9_]*=\S*|sudo|command|exec|env|nohup|time|then|do|else|!)\s+)*"
)
# Global git options before the subcommand: -C path, -c key=val, --flag[=value].
_GIT = _CMD_POS + r"(?:\S*/)?git(?:\s+-[cC]\s+\S+|\s+--[a-z][\w-]*(?:=\S+)?)*\s+"
# Rest of the same simple command.
_REST = r"[^;&|]*"
# AI attribution trailers (matched on the raw command, case-insensitive).
_AI_TRAILER = re.compile(r"(?i)co-authored-by\s*[:=]|generated with \[?(?:claude code|codex|cursor)")
# Commit identity keys and env vars (skeletons are lower-cased).
_IDENT_KEY = r"(?:user|author|committer)\.(?:name|email)\b"
_IDENT_ENV = re.compile(r"\bgit_(?:author|committer)_(?:name|email)=")
_IDENTITY_AGENT_MSG = (
    "Denied: commits must use the user's configured git identity only, with no AI "
    "Co-authored-by (or similar) trailers. Never change git config or override the "
    "author/committer."
)


def check_git(command: str, config: dict[str, str] | None = None) -> tuple[str, str, str] | None:
    """Return (decision, user_message, agent_message), or None to allow.

    ``config`` (default: :func:`load_config`) only relaxes the AI-trailer deny
    (``attribution: keep``) and the identity-override deny (``commit_guard: off``).
    """
    config = config or load_config()
    guard = config["commit_guard"] != "off"
    allow_push = config.get("push") == "allow"
    skeletons = command_skeletons(command)
    verdicts = [v for v in (_check_git_skeleton(s, guard, allow_push) for s in skeletons) if v]
    # Trailers live in quotes / heredocs (masked in skeletons): scan the raw text,
    # but only when a real ``git commit`` runs.
    if (
        config["attribution"] != "keep"
        and _AI_TRAILER.search(command)
        and any(re.search(_GIT + r"commit\b", s) for s in skeletons)
    ):
        verdicts.append(
            (
                "deny",
                "Blocked: AI attribution trailer in a git commit (Co-authored-by / "
                "Generated with Claude Code / Codex / Cursor). Commits are authored by you only.",
                _IDENTITY_AGENT_MSG + " Remove the AI trailer from the commit message.",
            )
        )
    for wanted in ("deny", "ask"):
        for verdict in verdicts:
            if verdict[0] == wanted:
                return verdict
    return None


# Destructive push forms: force (incl. -f inside short-flag clusters), mirror, delete, prune,
# and refspecs starting with "+" (force) or ":" (delete).
_PUSH_DESTRUCTIVE = re.compile(
    _GIT + r"push\b" + _REST
    + r"(?:\s--(?:force(?:-with-lease|-if-includes)?|mirror|delete|prune)\b"
    + r"|\s-[a-z]*[fd][a-z]*(?=\s|$)|\s\+\S|\s:\S)"
)


def _check_git_skeleton(
    lower: str, identity_guard: bool = True, allow_push: bool = False
) -> tuple[str, str, str] | None:
    # Push: denied unless config push=allow; destructive pushes are always denied.
    if allow_push and re.search(_GIT + r"push\b", lower) and _PUSH_DESTRUCTIVE.search(lower):
        return (
            "deny",
            "Blocked: destructive git push (force / mirror / delete). Plain push is allowed "
            "in this repo; run destructive pushes yourself.",
            "Denied: force, mirror, delete or +/: refspec pushes are never allowed for agents. "
            "Use a plain `git push`; ask the user for anything destructive.",
        )
    if not allow_push and re.search(_GIT + r"push\b", lower):
        return (
            "deny",
            "Blocked: git push. You own remotes — agents must never push "
            "(including force-push). Push yourself when ready.",
            "Denied: agents must not git push or force-push. The user owns "
            "push. Do not retry push; ask the user to push if needed. "
            "Only commit when the user explicitly asked.",
        )

    # Deny: git reset --hard
    if re.search(_GIT + r"reset\b" + _REST + r"--hard\b", lower):
        return (
            "deny",
            "Blocked: git reset --hard (destructive).",
            "Denied: git reset --hard is destructive. Agents must not run it.",
        )

    # Deny: git clean -f / -fd (and similar force cleans)
    if re.search(_GIT + r"clean\b" + _REST + r"\s-[a-z]*f[a-z]*\b", lower) or re.search(
        _GIT + r"clean\b" + _REST + r"--force\b", lower
    ):
        return (
            "deny",
            "Blocked: git clean with force (destructive).",
            "Denied: git clean -f/-fd is destructive. Agents must not run it.",
        )

    # Deny: git filter-branch
    if re.search(_GIT + r"filter-branch\b", lower):
        return (
            "deny",
            "Blocked: git filter-branch (history rewrite).",
            "Denied: git filter-branch rewrites history. Agents must not run it.",
        )

    # Deny: interactive rebase
    if re.search(_GIT + r"rebase\b" + _REST + r"\s(-i|--interactive)\b", lower):
        return (
            "deny",
            "Blocked: interactive git rebase.",
            "Denied: interactive rebase (git rebase -i) is not allowed for agents.",
        )

    # Deny: commit identity override (git config writes, -c, --author, GIT_AUTHOR_* / GIT_COMMITTER_*)
    if identity_guard and _identity_override(lower):
        return (
            "deny",
            "Blocked: git identity override (git config user.*/author.*/committer.*, "
            "-c user.*, --author, GIT_AUTHOR_*/GIT_COMMITTER_*). Commits use your "
            "configured identity only.",
            _IDENTITY_AGENT_MSG,
        )

    # Ask: git commit --amend
    if re.search(_GIT + r"commit\b" + _REST + r"--amend\b", lower):
        return (
            "ask",
            "Confirm git commit --amend. Agents may commit only when you "
            "explicitly asked; amend still needs your approval.",
            "Amend requires user confirmation. Only commit when the user "
            "explicitly asked; amend still needs UI ask. Do not push.",
        )

    # Ask: non-interactive rebase
    if re.search(_GIT + r"rebase\b", lower):
        return (
            "ask",
            "Confirm non-interactive git rebase.",
            "git rebase requires user confirmation before running. Do not push.",
        )

    return None


def _identity_override(lower: str) -> bool:
    if _IDENT_ENV.search(lower):
        return True
    # Global ``-c user.name=…`` (``_GIT`` would swallow it as a global option).
    if re.search(
        _CMD_POS + r"(?:\S*/)?git(?:\s+-[cC]\s+\S+|\s+--[a-z][\w-]*(?:=\S+)?)*?\s+-c\s+"
        + _IDENT_KEY + r"=",
        lower,
    ):
        return True
    if re.search(_GIT + r"commit\b" + _REST + r"\s--author\b", lower):
        return True
    # ``git config`` writes on identity keys; reads (no value, --get*, --list) pass.
    for m in re.finditer(_GIT + r"config\b(" + _REST + r")", lower):
        args = m.group(1)
        if not re.search(_IDENT_KEY, args):
            continue
        if re.search(r"--(?:unset|unset-all|replace-all|add)\b|^\s*(?:set|unset)\b", args):
            return True
        if re.search(_IDENT_KEY + r"\s+[^\s>)]", args) and not re.search(r"--get", args):
            return True
    return False


# --- CLI / input --------------------------------------------------------------


def parse_client(argv: list[str] | None = None) -> str:
    parser = argparse.ArgumentParser(add_help=False)
    parser.add_argument("--client", choices=CLIENTS, default="cursor")
    args, _ = parser.parse_known_args(argv)
    return args.client


def read_payload() -> dict | None:
    """Return the stdin JSON object, ``{}`` for empty input, None if invalid."""
    try:
        raw = sys.stdin.read()
        data = json.loads(raw) if raw.strip() else {}
    except json.JSONDecodeError:
        return None
    return data if isinstance(data, dict) else {}


def tool_input(data: dict) -> dict:
    ti = data.get("tool_input")
    return ti if isinstance(ti, dict) else {}


def shell_command(client: str, data: dict) -> str:
    if client == "cursor":
        command = data.get("command") or ""
    else:
        command = tool_input(data).get("command") or data.get("command") or ""
    return command if isinstance(command, str) else str(command)


def _patch_added_lines(patch: str) -> str:
    """Added lines of an apply_patch / unified diff payload (removed lines are ignored)."""
    added = [
        line[1:]
        for line in patch.splitlines()
        if line.startswith("+") and not line.startswith("+++")
    ]
    return "\n".join(added)


def edit_payload_strings(client: str, data: dict) -> list[str]:
    """Strings to scan for secrets in a write/edit tool call."""
    chunks: list[str] = []
    if client == "cursor":
        collect_strings(data, chunks)
        return chunks
    ti = tool_input(data)
    tool = data.get("tool_name") or ""
    if client == "codex" and tool == "apply_patch":
        patch = ti.get("command") or ti.get("patch") or ti.get("input") or ""
        if isinstance(patch, list):
            patch = "\n".join(str(p) for p in patch)
        if isinstance(patch, str) and patch:
            chunks.append(_patch_added_lines(patch) if "\n+" in patch else patch)
            return chunks
    for key in ("content", "new_string", "contents", "text", "patch", "command", "input"):
        if key in ti:
            collect_strings(ti[key], chunks)
    edits = ti.get("edits")
    if isinstance(edits, list):
        for edit in edits:
            if isinstance(edit, dict) and "new_string" in edit:
                collect_strings(edit["new_string"], chunks)
    return chunks


# --- Output adapters -----------------------------------------------------------


def _emit(obj: dict | None) -> NoReturn:
    if obj is not None:
        print(json.dumps(obj))
    sys.exit(0)


def respond_tool(
    client: str,
    decision: str,
    user_message: str | None = None,
    agent_message: str | None = None,
) -> NoReturn:
    """Answer a shell / tool gate with allow | deny | ask."""
    if client == "cursor":
        out: dict = {"permission": decision}
        if user_message:
            out["user_message"] = user_message
        if agent_message:
            out["agent_message"] = agent_message
        _emit(out)

    if decision == "allow":
        _emit(None)

    reason = agent_message or user_message or "Blocked by project hook."
    if client == "codex" and decision == "ask":
        # Codex 0.172 rejects permissionDecision "ask"; fail safe to deny.
        decision = "deny"
        reason = (
            "Needs user confirmation (Codex hooks cannot ask): "
            + (user_message or "")
            + " "
            + (agent_message or "")
            + " Ask the user to run it themselves or approve explicitly."
        ).replace("  ", " ")
    _emit(
        {
            "hookSpecificOutput": {
                "hookEventName": "PreToolUse",
                "permissionDecision": decision,
                "permissionDecisionReason": reason,
            }
        }
    )


def respond_prompt(client: str, block: bool, message: str | None = None) -> NoReturn:
    """Answer a prompt-submit gate."""
    if client == "cursor":
        out: dict = {"continue": not block}
        if message:
            out["user_message"] = message
        _emit(out)
    if not block:
        _emit(None)
    _emit({"decision": "block", "reason": message or "Blocked by project hook."})


def respond_context(client: str, event: str, text: str | None) -> NoReturn:
    """Add context for the agent (``SessionStart``); no text → exit 0, no output.

    Claude and Codex share ``hookSpecificOutput.additionalContext``; Cursor is not
    wired for context hooks, so it never gets output.
    """
    if not text or client == "cursor":
        _emit(None)
    _emit({"hookSpecificOutput": {"hookEventName": event, "additionalContext": text}})
