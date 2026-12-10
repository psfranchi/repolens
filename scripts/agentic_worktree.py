"""Worktree helpers shared by herdr-crew (``spawn --worktree``) and the doctor.

Worktrunk (``wt``, https://github.com/max-sixty/worktrunk) is used when its binary is found;
otherwise plain ``git worktree``. Never removes worktrees. Python 3 stdlib only.

Worktrunk resolution (``find_worktrunk``):
  1. ``AGENTIC_WORKTRUNK`` env: ``0`` / ``off`` disables worktrunk; a path forces that binary.
  2. ``wt`` (then ``git-wt``) on PATH.
  3. Well-known install dirs not on PATH (``~/.cargo/bin``, Homebrew). ``wt config shell init``
     defines a shell *function* named ``wt``; scripts cannot call it, so they need the binary.
  A candidate counts only if ``<bin> --version`` prints ``wt <version>``.
"""

from __future__ import annotations

import os
import re
import shlex
import shutil
import subprocess
from dataclasses import dataclass
from pathlib import Path
from typing import Callable, Optional

WORKTRUNK_ENV = "AGENTIC_WORKTRUNK"
WORKTRUNK_NAMES = ("wt", "git-wt")
WORKTRUNK_DIRS = ("~/.cargo/bin", "/home/linuxbrew/.linuxbrew/bin", "/opt/homebrew/bin", "/usr/local/bin")
VERSION_RE = re.compile(r"^(?:wt|worktrunk|git-wt)\s+v?(\d+\.\d+[\w.+-]*)", re.M)

# argv, cwd -> (returncode, stdout, stderr)
Runner = Callable[[list, Optional[Path]], "tuple[int, str, str]"]


class WorktreeError(Exception):
    pass


def subprocess_runner(argv: list, cwd: "Path | None" = None) -> "tuple[int, str, str]":
    try:
        p = subprocess.run(argv, cwd=cwd, capture_output=True, text=True, timeout=120,
                           stdin=subprocess.DEVNULL)
    except FileNotFoundError:
        return 127, "", f"{argv[0]}: not found"
    except subprocess.TimeoutExpired:
        return 124, "", f"{shlex.join(argv[:3])}: timed out"
    return p.returncode, p.stdout, p.stderr


# --- worktrunk detection ---------------------------------------------------------------


@dataclass(frozen=True)
class Worktrunk:
    path: str
    version: str
    on_path: bool


def worktrunk_version(binary: str, runner: Runner = subprocess_runner) -> "str | None":
    rc, out, _ = runner([binary, "--version"], None)
    m = VERSION_RE.search(out) if rc == 0 else None
    return m.group(1) if m else None


def find_worktrunk(env: "dict | None" = None, runner: Runner = subprocess_runner,
                   extra_dirs: "tuple[str, ...] | None" = None) -> "Worktrunk | None":
    env = dict(os.environ if env is None else env)
    override = env.get(WORKTRUNK_ENV, "").strip()
    if override.lower() in ("0", "off", "no", "false", "none"):
        return None
    path_var = env.get("PATH", "")
    if override:
        v = worktrunk_version(override, runner)
        return Worktrunk(override, v, False) if v else None
    for name in WORKTRUNK_NAMES:
        found = shutil.which(name, path=path_var)
        if found and (v := worktrunk_version(found, runner)):
            return Worktrunk(found, v, True)
    on_path = {os.path.realpath(d) for d in path_var.split(os.pathsep) if d}
    home = env.get("HOME") or os.path.expanduser("~")
    for d in WORKTRUNK_DIRS if extra_dirs is None else extra_dirs:
        d = d.replace("~", home, 1) if d.startswith("~") else d
        if os.path.realpath(d) in on_path:
            continue
        cand = os.path.join(d, "wt")
        if os.path.isfile(cand) and os.access(cand, os.X_OK) and (v := worktrunk_version(cand, runner)):
            return Worktrunk(cand, v, False)
    return None


# --- worktrees -------------------------------------------------------------------------


def sanitize(branch: str) -> str:
    """Directory-safe branch name (worktrunk's default ``{{ branch | sanitize }}``)."""
    return re.sub(r"[/\\]", "-", branch)


def list_worktrees(repo: Path, runner: Runner = subprocess_runner) -> "list[dict]":
    """``git worktree list --porcelain`` as [{'path': Path, 'branch': str|None}, ...] (main first)."""
    rc, out, err = runner(["git", "-C", str(repo), "worktree", "list", "--porcelain"], None)
    if rc != 0:
        raise WorktreeError(f"git worktree list failed: {(err or out).strip()}")
    items: list = []
    for line in out.splitlines():
        if line.startswith("worktree "):
            items.append({"path": Path(line[len("worktree "):]), "branch": None})
        elif line.startswith("branch ") and items:
            ref = line[len("branch "):]
            items[-1]["branch"] = ref[len("refs/heads/"):] if ref.startswith("refs/heads/") else ref
    return items


def main_worktree(repo: Path, runner: Runner = subprocess_runner) -> Path:
    items = list_worktrees(repo, runner)
    return items[0]["path"] if items else repo


@dataclass
class WorktreePlan:
    branch: str
    tool: str  # "existing" | "wt" | "git"
    path: "Path | None"  # known path (existing / git); wt decides its own (predicted here)
    cmd: "list | None"  # command to create it; None when it exists
    note: str = ""


def plan_worktree(repo: Path, branch: str, base: "str | None" = None,
                  worktrunk: "Worktrunk | None" = None,
                  runner: Runner = subprocess_runner) -> WorktreePlan:
    """Decide how to get a worktree for ``branch`` (read-only: runs git queries only)."""
    if branch.startswith("-"):
        raise WorktreeError(f"invalid branch name {branch!r}")
    rc, _, _ = runner(["git", "-C", str(repo), "check-ref-format", "--branch", branch], None)
    if rc != 0:
        raise WorktreeError(f"invalid branch name {branch!r}")
    for wt in list_worktrees(repo, runner):
        if wt["branch"] == branch:
            note = f"worktree for {branch} exists; --base {base} ignored" if base else ""
            return WorktreePlan(branch, "existing", wt["path"], None, note)
    rc, _, _ = runner(["git", "-C", str(repo), "show-ref", "--verify", "--quiet", f"refs/heads/{branch}"], None)
    branch_exists = rc == 0
    note = f"branch {branch} exists; --base {base} ignored" if branch_exists and base else ""
    main = main_worktree(repo, runner)
    default_path = main.parent / f"{main.name}.{sanitize(branch)}"
    if worktrunk:
        cmd = [worktrunk.path, "-C", str(main), "switch"]
        if not branch_exists:
            cmd.append("--create")
        cmd.append(branch)
        if base and not branch_exists:
            cmd += ["--base", base]
        cmd.append("--no-cd")
        return WorktreePlan(branch, "wt", default_path, cmd, note)
    cmd = ["git", "-C", str(main), "worktree", "add"]
    if branch_exists:
        cmd += [str(default_path), branch]
    else:
        cmd += ["-b", branch, str(default_path)] + ([base] if base else [])
    return WorktreePlan(branch, "git", default_path, cmd, note)


def ensure_worktree(repo: Path, plan: WorktreePlan, runner: Runner = subprocess_runner) -> Path:
    """Run ``plan.cmd`` (if any) and return the worktree path for ``plan.branch``."""
    if plan.cmd is None:
        assert plan.path is not None
        return plan.path
    rc, out, err = runner(plan.cmd, None)
    if rc != 0:
        raise WorktreeError(f"`{shlex.join(plan.cmd)}` failed (exit {rc}): {(err or out).strip()}")
    for wt in list_worktrees(repo, runner):
        if wt["branch"] == plan.branch:
            return wt["path"]
    raise WorktreeError(f"`{shlex.join(plan.cmd)}` succeeded but no worktree for {plan.branch} is listed")


def worktree_path(repo: Path, branch: str, base: "str | None" = None, *,
                  worktrunk: "Worktrunk | None" = None, runner: Runner = subprocess_runner) -> Path:
    """Create or reuse the worktree for ``branch`` and return its path."""
    return ensure_worktree(repo, plan_worktree(repo, branch, base, worktrunk, runner), runner)


def remove_hint(branch: "str | None", path: Path, worktrunk: "Worktrunk | None") -> str:
    if worktrunk and branch:
        return f"wt remove {shlex.quote(branch)}"
    return f"git worktree remove {shlex.quote(str(path))}"
