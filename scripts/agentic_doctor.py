#!/usr/bin/env python3
"""Check the dev tools agents rely on and record them in AGENTS.md (never installs anything).

Usage:
  python3 scripts/agentic_doctor.py [--target DIR] [--json] [--no-write]

Prints a table (present / present as alias / missing, required vs recommended vs optional),
the worktrunk status and the herdr integrations + global skill, then writes a generated Environment block
between ``<!-- agentic:env:start -->`` and ``<!-- agentic:env:end -->`` in ``<target>/AGENTS.md``
(tool -> invoke as, missing list, worktree mode, herdr). The block has no timestamps or
versions, so re-runs on an unchanged machine are no-ops. ``--no-write`` only prints.

Exit 0, or 1 when a required tool (git, python3) is missing. Python 3 stdlib only.
"""

from __future__ import annotations

import argparse
import json
import os
import re
import shutil
import sys
from dataclasses import asdict, dataclass
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import agentic_worktree as worktree  # noqa: E402

ENV_START, ENV_END = "<!-- agentic:env:start -->", "<!-- agentic:env:end -->"
ENV_PLACEHOLDER = f"{ENV_START}\n_Environment: filled by `scripts/agentic_doctor.py` at install._\n{ENV_END}"
WORKTRUNK_URL = "https://github.com/max-sixty/worktrunk"
HERDR_KINDS = ("claude", "codex")
# Global herdr skill per client (relative to HOME); compared with ``herdr --skill``.
HERDR_SKILL_PATHS = {"claude": ".claude/skills/herdr/SKILL.md", "codex": ".agents/skills/herdr/SKILL.md"}

# (tool, names tried in order, level, purpose). The first name is the canonical one.
TOOLS: tuple = (
    ("git", ("git",), "required", "version control"),
    ("python3", ("python3",), "required", "agentic scripts and hooks"),
    ("rg", ("rg",), "recommended", "search text"),
    ("fd", ("fd", "fdfind"), "recommended", "find files"),
    ("jq", ("jq",), "recommended", "JSON (herdr / CLI output)"),
    ("bat", ("bat", "batcat"), "recommended", "view files"),
    ("tree", ("tree",), "recommended", "directory map"),
    ("fzf", ("fzf",), "recommended", "fuzzy picker"),
    ("curl", ("curl",), "recommended", "HTTP"),
    ("tmux", ("tmux",), "recommended", "terminal multiplexer"),
    ("shellcheck", ("shellcheck",), "recommended", "lint *.sh"),
    ("make", ("make",), "recommended", "build"),
    ("cc", ("cc", "gcc", "clang"), "recommended", "C compiler (build-essential)"),
    ("unzip", ("unzip",), "recommended", "archives"),
    ("claude", ("claude",), "optional", "Claude Code CLI"),
    ("codex", ("codex",), "optional", "Codex CLI"),
    ("cursor-agent", ("cursor-agent",), "optional", "Cursor CLI"),
    ("herdr", ("herdr",), "optional", "visible agent panes (herdr-crew)"),
)


@dataclass
class ToolStatus:
    tool: str
    level: str
    purpose: str
    invoke: "str | None"  # command name to type; None when missing
    path: "str | None"

    @property
    def status(self) -> str:
        if self.invoke is None:
            return "missing"
        return "present" if self.invoke == self.tool else "alias"


def check_tools(path_var: str) -> "list[ToolStatus]":
    out = []
    for tool, names, level, purpose in TOOLS:
        invoke = found = None
        for name in names:
            found = shutil.which(name, path=path_var)
            if found:
                invoke = name
                break
        out.append(ToolStatus(tool, level, purpose, invoke, found))
    return out


def herdr_integrations(herdr: "str | None", runner: worktree.Runner) -> "dict[str, str]":
    """``herdr integration status`` -> {kind: status word} for claude / codex."""
    if not herdr:
        return {}
    rc, out, _ = runner([herdr, "integration", "status"], None)
    if rc != 0:
        return {}
    found = {}
    for line in out.splitlines():
        m = re.match(r"\s*([\w-]+):\s*([^(]+?)\s*(?:\(|$)", line)
        if m and m.group(1) in HERDR_KINDS:
            found[m.group(1)] = m.group(2).strip()
    return found


def herdr_skills(herdr: "str | None", home: "str | None",
                 runner: worktree.Runner) -> "dict[str, str]":
    """{kind: current | outdated | missing | unknown} for the global herdr skill files."""
    if not herdr:
        return {}
    rc, expected, _ = runner([herdr, "--skill"], None)
    found = {}
    for kind, rel in HERDR_SKILL_PATHS.items():
        path = Path(home or "~").expanduser() / rel
        if not path.is_file():
            found[kind] = "missing"
        elif rc != 0 or not expected.strip():
            found[kind] = "unknown"
        else:
            try:
                same = path.read_text(encoding="utf-8").strip() == expected.strip()
            except (OSError, UnicodeDecodeError):
                same = False
            found[kind] = "current" if same else "outdated"
    return found


def herdr_skill_fix(kind: str) -> str:
    rel = HERDR_SKILL_PATHS[kind]
    return f"mkdir -p ~/{rel.rsplit('/', 1)[0]} && herdr --skill > ~/{rel}"


@dataclass
class Report:
    tools: "list[ToolStatus]"
    worktrunk: "worktree.Worktrunk | None"
    herdr: "dict[str, str]"
    herdr_skills: "dict[str, str]"

    @property
    def missing_required(self) -> "list[str]":
        return [t.tool for t in self.tools if t.level == "required" and t.invoke is None]


def diagnose(env: "dict | None" = None, runner: worktree.Runner = worktree.subprocess_runner,
             worktrunk_dirs: "tuple[str, ...] | None" = None) -> Report:
    env = dict(os.environ if env is None else env)
    tools = check_tools(env.get("PATH", ""))
    wt = worktree.find_worktrunk(env, runner, worktrunk_dirs)
    herdr = next((t.path for t in tools if t.tool == "herdr"), None)
    return Report(tools, wt, herdr_integrations(herdr, runner),
                  herdr_skills(herdr, env.get("HOME"), runner))


# --- rendering ---------------------------------------------------------------------------


def worktree_line(wt: "worktree.Worktrunk | None") -> str:
    if wt is None:
        return (f"Worktrees: git worktree (worktrunk not installed — see docs/clients.md): "
                f"`git worktree add ../<repo>.<branch> -b <branch>`, `git worktree remove <path>`.")
    cmd = "wt" if wt.on_path else wt.path
    return (f"Worktrees: worktrunk (`{cmd} switch --create <branch>`, `{cmd} list`, "
            f"`{cmd} remove <branch>`); herdr-crew `spawn --worktree <branch>` uses it.")


def herdr_line(report: Report) -> str:
    herdr = next(t for t in report.tools if t.tool == "herdr")
    if herdr.invoke is None:
        return "herdr: not installed (optional; see docs/herdr.md)."
    skills = ", ".join(f"{k} {report.herdr_skills.get(k, 'unknown')}" for k in HERDR_KINDS)
    if not report.herdr:
        return f"herdr: installed (integration status unknown); skill: {skills}."
    parts = ", ".join(f"{k} {report.herdr.get(k, 'unknown')}" for k in HERDR_KINDS)
    return f"herdr: installed; integrations: {parts}; skill: {skills}."


def render_block(report: Report) -> str:
    present = [t for t in report.tools if t.invoke]
    missing = [t for t in report.tools if not t.invoke]
    lines = [
        ENV_START,
        "<!-- generated by scripts/agentic_doctor.py — re-run it after installing tools; edits here are overwritten -->",
        "",
        "**Environment** (this machine)",
        "",
        "| Tool | Invoke as |",
        "|------|-----------|",
    ]
    lines += [f"| {t.tool} | `{t.invoke}` |" for t in present]
    lines.append("")
    if missing:
        lines.append("Missing: " + ", ".join(f"{t.tool} ({t.level})" for t in missing) + ".")
    else:
        lines.append("Missing: none.")
    lines += [worktree_line(report.worktrunk), herdr_line(report), ENV_END]
    return "\n".join(lines)


def render_console(report: Report) -> str:
    rows = [("TOOL", "LEVEL", "STATUS", "INVOKE AS", "PATH")]
    for t in report.tools:
        status = {"present": "present", "alias": f"alias ({t.invoke})", "missing": "MISSING"}[t.status]
        rows.append((t.tool, t.level, status, t.invoke or "-", t.path or "-"))
    wt = report.worktrunk
    rows.append(("worktrunk", "recommended", f"present {wt.version}" if wt else "MISSING",
                 ("wt" if wt.on_path else wt.path) if wt else "-", wt.path if wt else "-"))
    widths = [max(len(r[i]) for r in rows) for i in range(len(rows[0]))]
    out = ["  ".join(c.ljust(w) for c, w in zip(r, widths)).rstrip() for r in rows]
    out.append("")
    if wt is None:
        out.append(f"worktrunk: not installed. Suggested: install it ({WORKTRUNK_URL}; see docs/clients.md). "
                   "Fallback in use: plain `git worktree`.")
    elif not wt.on_path:
        out.append(f"worktrunk: binary not on PATH; scripts use {wt.path} (add its dir to PATH for `wt`).")
    out.append(herdr_line(report))
    for kind in HERDR_KINDS:
        state = report.herdr_skills.get(kind)
        if state in ("missing", "outdated"):
            out.append(f"herdr skill ({kind}): {state}. Fix: `{herdr_skill_fix(kind)}`")
    hints = {"fd": "fd-find", "bat": "bat", "rg": "ripgrep", "cc": "build-essential"}
    missing = [t for t in report.tools if not t.invoke and t.level != "optional"]
    if missing:
        names = " ".join(hints.get(t.tool, t.tool) for t in missing)
        out.append(f"Missing tools — install yourself, e.g. `sudo apt install {names}` / `brew install {names}`. "
                   "The doctor never installs anything.")
    if report.missing_required:
        out.append("ERROR: required tool(s) missing: " + ", ".join(report.missing_required))
    return "\n".join(out)


def to_json(report: Report) -> dict:
    return {
        "tools": [dict(asdict(t), status=t.status) for t in report.tools],
        "worktrunk": asdict(report.worktrunk) if report.worktrunk else None,
        "herdr_integrations": report.herdr,
        "herdr_skills": report.herdr_skills,
        "missing_required": report.missing_required,
        "env_block": render_block(report),
    }


# --- AGENTS.md -----------------------------------------------------------------------------


ENV_RE = re.compile(re.escape(ENV_START) + r".*?" + re.escape(ENV_END), re.S)


def write_block(agents_md: Path, block: str) -> str:
    """Replace the env block in AGENTS.md. Returns 'updated', 'unchanged' or a skip reason."""
    if not agents_md.is_file():
        return f"skipped: {agents_md} not found"
    text = agents_md.read_text(encoding="utf-8")
    if not ENV_RE.search(text):
        return f"skipped: no {ENV_START} block in {agents_md}"
    new = ENV_RE.sub(lambda _m: block, text, count=1)
    if new == text:
        return "unchanged"
    agents_md.write_text(new, encoding="utf-8")
    return "updated"


def main(argv: "list | None" = None, env: "dict | None" = None,
         runner: worktree.Runner = worktree.subprocess_runner,
         worktrunk_dirs: "tuple[str, ...] | None" = None) -> int:
    ap = argparse.ArgumentParser(description=__doc__.split("\n\n")[0])
    ap.add_argument("--target", default=".", help="repo whose AGENTS.md gets the env block (default: .)")
    ap.add_argument("--json", action="store_true", help="print JSON instead of the table")
    ap.add_argument("--no-write", action="store_true", help="print only; do not touch AGENTS.md")
    a = ap.parse_args(argv)

    report = diagnose(env, runner, worktrunk_dirs)
    if a.json:
        print(json.dumps(to_json(report), indent=2))
    else:
        print(render_console(report))
    if not a.no_write:
        result = write_block(Path(a.target).resolve() / "AGENTS.md", render_block(report))
        print(f"agentic_doctor: AGENTS.md env block {result}", file=sys.stderr if a.json else sys.stdout)
    return 1 if report.missing_required else 0


if __name__ == "__main__":
    sys.exit(main())
