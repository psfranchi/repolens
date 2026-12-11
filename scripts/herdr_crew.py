"""herdr-crew: run role agents visibly in herdr panes (one ``crew`` tab per workspace).

Library behind ``scripts/herdr-crew``. Shells out to the ``herdr`` CLI and parses its JSON.
Python 3 stdlib only. See docs/herdr.md for the contract.

Exit codes: 0 ok · 1 herdr / runtime error · 2 usage or environment error ·
3 agent needs attention (blocked, not ready, timed out, stalled).
"""

from __future__ import annotations

import argparse
import json
import os
import re
import shlex
import stat
import subprocess
import sys
import textwrap
import time
from datetime import datetime
from pathlib import Path
from typing import Callable, TextIO

sys.path.insert(0, str(Path(__file__).resolve().parent))
from agentic_sync import split_frontmatter  # noqa: E402
import agentic_worktree as worktree  # noqa: E402

# Optional engine advisor for ``--kind auto`` (ships in .agents/hooks/ so hooks could use it too).
# No bytecode next to the hooks: a ``__pycache__`` there withholds the Codex hook bypass.
sys.path.insert(0, str(Path(__file__).resolve().parent.parent / ".agents" / "hooks"))
_write_bytecode, sys.dont_write_bytecode = sys.dont_write_bytecode, True
try:
    import _advisor as advisor  # noqa: E402
except ImportError:  # template not fully installed: --kind auto falls back to the caller engine
    advisor = None
finally:
    sys.dont_write_bytecode = _write_bytecode

CREW_LABEL = "crew"
KINDS = ("claude", "codex")
KIND_CHOICES = (*KINDS, "auto")
# Same as _advisor.CODEX_MARKERS; kept here so caller detection works without the advisor module.
CODEX_MARKERS = ("CODEX_THREAD_ID", "CODEX_SANDBOX", "CODEX_SANDBOX_NETWORK_DISABLED")
NAME_RE = re.compile(r"[a-z][a-z0-9_-]{0,31}\Z")
PANE_ID_RE = re.compile(r"[^:\s]+:p\d+\Z")
DEFAULT_TIMEOUT_MS = 600_000
START_TIMEOUT_MS = 60_000
BRIEF_TIMEOUT_MS = 120_000
SHELL_WAIT_S = 10.0
SCREEN_SETTLE_S = 1.5
REPORT_DIR = ".agentic/runs"
REPORT_BEGIN = "BEGIN REPORT"
REPORT_END = "END REPORT"
PREVIEW_LINES = 15

EXIT_ERROR = 1
EXIT_USAGE = 2
EXIT_ATTENTION = 3

# argv, timeout seconds -> (returncode, stdout, stderr)
Runner = Callable[[list, "float | None"], "tuple[int, str, str]"]


class CrewError(Exception):
    def __init__(self, message: str, exit_code: int = EXIT_ERROR):
        super().__init__(message)
        self.exit_code = exit_code


class HerdrError(CrewError):
    """A herdr command failed; ``code`` is herdr's error code when it sent one."""

    def __init__(self, code: str, message: str, argv: list):
        super().__init__(f"herdr {' '.join(argv[:2])}: {message} [{code}]")
        self.code = code


def subprocess_runner(argv: list, timeout: "float | None") -> "tuple[int, str, str]":
    try:
        p = subprocess.run(argv, capture_output=True, text=True, timeout=timeout)
    except FileNotFoundError:
        raise CrewError("`herdr` not found on PATH", EXIT_USAGE) from None
    except subprocess.TimeoutExpired:
        raise CrewError(f"`{shlex.join(argv[:3])}` did not return within {timeout:.0f}s") from None
    return p.returncode, p.stdout, p.stderr


# --- herdr client ------------------------------------------------------------------


def _dry_result(args: tuple) -> dict:
    """Placeholder responses for --dry-run (assumes an empty session: no crew tab, no agents)."""
    group, cmd = (args + ("", ""))[:2]
    if (group, cmd) == ("tab", "create"):
        return {"tab": {"tab_id": "<crew_tab>"}, "root_pane": {"pane_id": "<root_pane>"}}
    if (group, cmd) == ("workspace", "create"):
        return {"workspace": {"workspace_id": "<workspace>"}, "root_pane": {"pane_id": "<root_pane>"}}
    if (group, cmd) == ("pane", "split"):
        return {"pane": {"pane_id": "<new_pane>"}}
    if (group, cmd) == ("agent", "get"):
        return {"agent": {"name": args[2], "pane_id": "<pane>", "tab_id": "<crew_tab>", "agent_status": "idle"}}
    if (group, cmd) == ("agent", "start"):
        return {"agent": {"name": args[2], "agent_status": "idle"}}
    if (group, cmd) == ("agent", "prompt"):
        return {"agent": {"name": args[2], "agent_status": "done"}}
    return {"tabs": [], "panes": [], "agents": []}


class Herdr:
    def __init__(self, runner: "Runner | None" = None, dry_run: bool = False, out: TextIO = sys.stdout):
        self.runner = runner or subprocess_runner
        self.dry_run = dry_run
        self.out = out

    def _exec(self, args: tuple, timeout: "float | None") -> str:
        argv = ["herdr", *args]
        rc, stdout, stderr = self.runner(argv, timeout)
        if rc != 0:
            code, message = "error", (stderr or stdout).strip() or f"exit {rc}"
            try:
                err = json.loads(stderr).get("error") or {}
                code = str(err.get("code") or code)
                message = str(err.get("message") or message)
            except (ValueError, AttributeError):
                pass
            raise HerdrError(code, message, list(args))
        return stdout

    def call(self, *args: str, timeout: "float | None" = 60) -> dict:
        """Run a JSON command and return its ``result`` object."""
        if self.dry_run:
            print("herdr " + shlex.join(args), file=self.out)
            return _dry_result(args)
        stdout = self._exec(args, timeout)
        try:
            result = json.loads(stdout).get("result")
        except (ValueError, AttributeError):
            raise CrewError(f"herdr {' '.join(args[:2])}: unexpected output: {stdout[:200]!r}") from None
        return result if isinstance(result, dict) else {}

    def text(self, *args: str, timeout: "float | None" = 60) -> str:
        """Run a command whose output is plain text (``agent read``)."""
        if self.dry_run:
            print("herdr " + shlex.join(args), file=self.out)
            return ""
        return self._exec(args, timeout)


def _items(result: dict, key: str) -> list:
    value = result.get(key)
    return [x for x in value if isinstance(x, dict)] if isinstance(value, list) else []


def _pane_id(obj: object) -> str:
    """A pane id from a pane object or a bare id string."""
    if isinstance(obj, dict):
        obj = obj.get("pane_id")
    if not isinstance(obj, str) or not obj:
        raise CrewError("herdr response did not include a pane id")
    return obj


def _pane_seq(pane_id: str) -> int:
    m = re.search(r":p(\d+)$", pane_id)
    return int(m.group(1)) if m else -1


# --- context -----------------------------------------------------------------------


class Ctx:
    def __init__(self, herdr: Herdr, env: dict, cwd: Path, out: TextIO, err: TextIO,
                 git: "worktree.Runner | None" = None):
        self.h = herdr
        self.env = env
        self.cwd = cwd
        self.out = out
        self.err = err
        self.git = git or worktree.subprocess_runner  # git / wt commands for worktrees

    def say(self, msg: str = "") -> None:
        print(msg, file=self.out)

    @property
    def in_herdr(self) -> bool:
        return self.env.get("HERDR_ENV") == "1"

    def require_herdr(self) -> None:
        if not (self.in_herdr or self.h.dry_run):
            raise CrewError(
                "not running inside herdr (HERDR_ENV != 1). herdr-crew only controls the herdr "
                "session it runs in; start herdr first (see `herdr-crew up`).",
                EXIT_USAGE,
            )

    @property
    def workspace(self) -> str:
        ws = self.env.get("HERDR_WORKSPACE_ID", "")
        if ws:
            return ws
        if self.h.dry_run:
            return "<workspace>"
        raise CrewError("HERDR_WORKSPACE_ID is not set", EXIT_USAGE)

    def repo_root(self) -> Path:
        try:
            p = subprocess.run(
                ["git", "rev-parse", "--show-toplevel"],
                cwd=self.cwd, capture_output=True, text=True, timeout=10,
            )
            if p.returncode == 0 and p.stdout.strip():
                return Path(p.stdout.strip())
        except (OSError, subprocess.TimeoutExpired):
            pass
        return self.cwd

    def resolve_cwd(self, branch: "str | None" = None, base: "str | None" = None) -> Path:
        """Working directory for new crew panes: the repo root, or the worktree for ``branch``
        (created or reused via worktrunk when installed, else ``git worktree``)."""
        root = self.repo_root()
        if not branch:
            return root
        wt = worktree.find_worktrunk(self.env, self.git)
        try:
            plan = worktree.plan_worktree(root, branch, base, wt, self.git)
            if plan.note:
                self.say(f"crew: {plan.note}")
            if plan.cmd is None:
                self.say(f"crew: worktree {plan.path} (existing, branch {branch})")
                return plan.path
            tool = "worktrunk" if plan.tool == "wt" else "git worktree"
            if self.h.dry_run:
                self.say(f"{shlex.join(plan.cmd)}")
                self.say(f"# worktree via {tool}: {plan.path}"
                         + (" (worktrunk default path; its config may choose another)" if plan.tool == "wt" else ""))
                return plan.path
            path = worktree.ensure_worktree(root, plan, self.git)
        except worktree.WorktreeError as e:
            raise CrewError(str(e)) from None
        self.say(f"crew: worktree {path} (created via {tool}, branch {branch})")
        return path

    def worktree_hint(self) -> None:
        """Remind that worktrees outlive panes (herdr-crew never removes them)."""
        try:
            linked = worktree.list_worktrees(self.repo_root(), self.git)[1:]
        except worktree.WorktreeError:
            return
        if not linked:
            return
        wt = worktree.find_worktrunk(self.env, self.git)
        self.say("crew: worktrees are kept (never removed by herdr-crew). When done, remove with:")
        for item in linked:
            self.say(f"  {worktree.remove_hint(item['branch'], item['path'], wt)}   # {item['path']}")


# --- roles, names, panes -----------------------------------------------------------


def load_role(root: Path, role: str) -> bool:
    """Return the role's ``readonly`` flag; error if ``.agents/agents/<role>.md`` is missing."""
    d = root / ".agents" / "agents"
    path = d / f"{role}.md"
    if not NAME_RE.match(role) or not path.is_file():
        known = ", ".join(sorted(p.stem for p in d.glob("*.md"))) or "none"
        raise CrewError(f"unknown role {role!r} (in {d}: {known})", EXIT_USAGE)
    try:
        meta, _ = split_frontmatter(path.read_text(encoding="utf-8"))
    except ValueError as e:
        raise CrewError(f"{path}: {e}", EXIT_USAGE) from None
    return str(meta.get("readonly", "false")).lower() == "true"


def live_agents(h: Herdr) -> list:
    return _items(h.call("agent", "list"), "agents")


def pick_name(base: str, taken: set) -> str:
    if not NAME_RE.match(base):
        raise CrewError(f"invalid agent name {base!r} (must match [a-z][a-z0-9_-]{{0,31}})", EXIT_USAGE)
    if base not in taken:
        return base
    for i in range(2, 100):
        suffix = f"-{i}"
        candidate = base[: 32 - len(suffix)] + suffix
        if candidate not in taken:
            return candidate
    raise CrewError(f"no free agent name for {base!r}")


def find_crew_tab(h: Herdr, ws: str) -> "str | None":
    for tab in _items(h.call("tab", "list", "--workspace", ws), "tabs"):
        if tab.get("label") == CREW_LABEL and tab.get("tab_id"):
            return str(tab["tab_id"])
    return None


def require_crew_tab(ctx: Ctx) -> str:
    tab = find_crew_tab(ctx.h, ctx.workspace)
    if tab:
        return tab
    if ctx.h.dry_run:
        return "<crew_tab>"
    raise CrewError(f"no `{CREW_LABEL}` tab in workspace {ctx.workspace}", EXIT_USAGE)


def crew_panes(h: Herdr, ws: str, tab: str) -> list:
    panes = [p for p in _items(h.call("pane", "list", "--workspace", ws), "panes") if p.get("tab_id") == tab]
    return sorted(panes, key=lambda p: _pane_seq(str(p.get("pane_id", ""))))


def is_idle_shell(h: Herdr, pane_id: str) -> bool:
    """True when the shell itself is the pane's foreground process (no command, editor or agent)."""
    try:
        info = h.call("pane", "process-info", "--pane", pane_id).get("process_info") or {}
    except HerdrError:
        return False
    shell = info.get("shell_pid")
    procs = info.get("foreground_processes")
    if shell is None or not isinstance(procs, list):
        return False
    return all(isinstance(p, dict) and p.get("pid") == shell for p in procs)


def wait_for_shell(h: Herdr, pane_id: str, timeout_s: float = SHELL_WAIT_S) -> None:
    if h.dry_run:
        return
    deadline = time.monotonic() + timeout_s
    while not is_idle_shell(h, pane_id):
        if time.monotonic() > deadline:
            raise CrewError(f"pane {pane_id} has no idle shell prompt after {timeout_s:.0f}s")
        time.sleep(0.3)


def split_direction(width: int, height: int) -> str:
    """Split wide panes right and tall/narrow ones down (terminal cells are ~2:1)."""
    if width >= 2 * height and width >= 80:
        return "right"
    if height >= 16:
        return "down"
    return "right"


def pane_rect(h: Herdr, pane_id: str) -> "tuple[int, int]":
    layout = h.call("pane", "layout", "--pane", pane_id).get("layout") or {}
    for p in _items(layout, "panes"):
        if p.get("pane_id") == pane_id:
            rect = p.get("rect") or {}
            try:
                return int(rect.get("width", 0)), int(rect.get("height", 0))
            except (TypeError, ValueError):
                break
    return 0, 0


def acquire_pane(ctx: Ctx, cwd: Path, role: str, reuse: bool = True) -> str:
    """A pane in the crew tab ready for a new agent: create the tab, reuse an idle shell, or split.

    ``reuse=False`` always starts a fresh shell in ``cwd`` (``--cwd``): an idle shell may have
    moved to another directory than the one a trust guard checked."""
    h, ws, env = ctx.h, ctx.workspace, f"AGENTIC_ROLE={role}"
    tab = find_crew_tab(h, ws)
    if tab is None:
        r = h.call("tab", "create", "--workspace", ws, "--cwd", str(cwd), "--label", CREW_LABEL,
                   "--env", env, "--no-focus")
        tab_id = (r.get("tab") or {}).get("tab_id", "?")
        pane = _pane_id(r.get("root_pane"))
        ctx.say(f"crew: created tab {tab_id} ({CREW_LABEL}) in workspace {ws}")
        wait_for_shell(h, pane)
        return pane
    panes = crew_panes(h, ws, tab)
    busy = {a.get("pane_id") for a in live_agents(h)}
    for p in panes if reuse else []:
        pid = str(p.get("pane_id", ""))
        if pid and not p.get("agent") and pid not in busy and is_idle_shell(h, pid):
            ctx.say(f"crew: reusing idle pane {pid}")
            return pid
    if not panes:
        raise CrewError(f"crew tab {tab} has no panes")
    latest = str(panes[-1].get("pane_id"))
    direction = split_direction(*pane_rect(h, latest))
    r = h.call("pane", "split", latest, "--direction", direction, "--cwd", str(cwd),
               "--env", env, "--no-focus")
    pane = _pane_id(r.get("pane"))
    ctx.say(f"crew: split {latest} {direction} -> {pane}")
    wait_for_shell(h, pane)
    return pane


# --- agent interaction ---------------------------------------------------------------


def read_screens(ctx: Ctx, name: str, lines: int) -> "list[str]":
    """Pane text from scrollback, then the visible viewport (full-screen TUIs such as Codex
    keep their output on the alternate screen, which has no scrollback)."""
    screens = []
    for source in ("recent-unwrapped", "visible"):
        args = ["agent", "read", name, "--source", source]
        if source != "visible":
            args += ["--lines", str(lines)]
        try:
            screens.append(ctx.h.text(*args))
        except HerdrError as e:
            ctx.say(f"(could not read {name} {source}: {e})")
    return screens


def show_screen(ctx: Ctx, name: str, lines: int = 40) -> None:
    for screen in read_screens(ctx, name, lines):
        body = [line.rstrip() for line in screen.splitlines() if line.strip()]
        if body:
            ctx.say(f"--- {name}: screen ---\n" + "\n".join(body[-lines:]) + "\n--- end ---")
            return
    ctx.say(f"({name}: pane shows nothing yet; look at it in herdr)")


def attention(ctx: Ctx, name: str, what: str) -> CrewError:
    if not ctx.h.dry_run:
        time.sleep(SCREEN_SETTLE_S)  # a startup dialog may still be drawing
    show_screen(ctx, name)
    return CrewError(
        f"{name} {what}. Handle it in its pane yourself (focus it in herdr); herdr-crew never answers "
        f"prompts or approvals. Then continue with `herdr-crew ask {name} …` or check `herdr-crew read {name}`.",
        EXIT_ATTENTION,
    )


# GIT_* variables that can change which repository, worktree, config, objects or git binary the
# hooks' ``git rev-parse --show-toplevel`` (and any git they run) resolves. A herdr pane inherits
# the caller's environment uncleaned, so any of these there withholds the Codex hook bypass.
# Other GIT_* (GIT_EDITOR, GIT_PAGER, GIT_TERMINAL_PROMPT, GIT_ASKPASS, GIT_SSH*, ...) cannot.
REPO_LOCATING_GIT_VARS = frozenset({
    "GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY",
    "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_CEILING_DIRECTORIES", "GIT_DISCOVERY_ACROSS_FILESYSTEM",
    "GIT_NAMESPACE", "GIT_CONFIG", "GIT_CONFIG_GLOBAL", "GIT_CONFIG_SYSTEM", "GIT_CONFIG_NOSYSTEM",
    "GIT_CONFIG_COUNT", "GIT_CONFIG_PARAMETERS", "GIT_EXEC_PATH", "GIT_TEMPLATE_DIR",
})
REPO_LOCATING_GIT_PREFIXES = ("GIT_CONFIG_KEY_", "GIT_CONFIG_VALUE_")


def is_repo_locating_git_var(name: str) -> bool:
    return name in REPO_LOCATING_GIT_VARS or name.startswith(REPO_LOCATING_GIT_PREFIXES)


def git_free_env(env: dict) -> dict:
    """``env`` without any ``GIT_*`` variable: the environment of the guard's git calls and of
    the Codex it approves, so an inherited ``GIT_DIR`` / ``GIT_WORK_TREE`` cannot make the
    hooks resolve another checkout than the one checked."""
    return {k: v for k, v in env.items() if not k.startswith("GIT_")}


def _git_bytes(cwd: Path, *args: str, stdin: bytes = b"") -> "tuple[int, bytes]":
    """``git <args>`` in ``cwd`` with ``git_free_env``. ``(returncode, stdout)``; ``(-1, b"")``
    when git cannot run."""
    try:
        p = subprocess.run(["git", *args], cwd=cwd, env=git_free_env(dict(os.environ)),
                           input=stdin, capture_output=True, timeout=10)
    except (OSError, subprocess.TimeoutExpired):
        return -1, b""
    return p.returncode, p.stdout


def _git(cwd: Path, *args: str) -> "tuple[int, str]":
    """``_git_bytes`` decoded with the file-system encoding (paths survive byte for byte)."""
    rc, out = _git_bytes(cwd, *args)
    return rc, os.fsdecode(out)


def _git_path(cwd: Path, *args: str) -> "Path | None":
    """Absolute path printed by ``git rev-parse <args>`` in ``cwd``, or None outside a repo.
    Only the output terminator is removed: a path may end in a space."""
    rc, out = _git(cwd, "rev-parse", "--path-format=absolute", *args)
    out = out[:-1] if out.endswith("\n") else out
    return Path(out).resolve() if rc == 0 and out else None


def _worktree_paths(main_top: Path) -> "set[Path]":
    """The main checkout and every linked worktree that ``git worktree list`` reports (NUL
    separated, so a path with a newline is not split)."""
    rc, out = _git(main_top, "worktree", "list", "--porcelain", "-z")
    paths = {main_top}
    if rc == 0:
        for field in out.split("\0"):
            if field.startswith("worktree "):
                paths.add(Path(field[len("worktree "):]).resolve())
    return paths


def trusted_toplevel(cwd: Path, anchor: Path) -> "Path | None":
    """The git toplevel of ``cwd`` when it is ``anchor``'s repository (the main checkout) or one
    of its registered worktrees; None otherwise. A directory whose ``.git`` file merely points
    at our git dir is not registered, so it is refused."""
    main_common = _git_path(anchor, "--git-common-dir")
    common = _git_path(cwd, "--git-common-dir")
    top = _git_path(cwd, "--show-toplevel")
    if main_common is None or common != main_common or top is None:
        return None
    return top if top in _worktree_paths(main_common.parent) else None


# Files whose content Codex runs as hooks: the hook config and the scripts it invokes.
HOOK_PATHS = (".codex", ".agents/hooks")
HOOK_BASE_REF = "refs/heads/main"


def _main_hook_blobs(top: Path) -> "dict[str, str] | None":
    """``{path: blob id}`` of every hook file in ``main``'s tree; a non-regular entry (link,
    submodule) maps to ``""`` so it never matches. None = could not read the tree."""
    rc, out = _git_bytes(top, "ls-tree", "-r", "-z", "--full-tree", HOOK_BASE_REF, "--", *HOOK_PATHS)
    if rc != 0:
        return None
    blobs = {}
    for rec in out.split(b"\0"):
        if rec:
            meta, _, path = rec.partition(b"\t")
            mode, _, oid = meta.split(b" ")
            blobs[os.fsdecode(path)] = oid.decode() if mode in (b"100644", b"100755") else ""
    return blobs


def _disk_hook_files(top: Path, changed: list) -> "dict[str, Path] | None":
    """Every regular file under the hook dirs of ``top``, ignored ones included, keyed by its
    repo-relative path. Links (at any level), other file types and ``__pycache__`` dirs (Python
    imports bytecode from them) go to ``changed`` instead. None = a dir could not be read."""
    files: dict = {}
    failed: list = []
    for base in HOOK_PATHS:
        cur = top
        for part in Path(base).parts:  # the dirs on the way must be real dirs too
            cur = cur / part
            if cur.is_symlink() or (cur.exists() and not cur.is_dir()):
                changed.append(cur.relative_to(top).as_posix())
                break
        else:
            for dirpath, dirnames, filenames in os.walk(cur, onerror=failed.append):
                for name in sorted(dirnames):  # os.walk lists dir links here, never follows them
                    p = Path(dirpath, name)
                    if name == "__pycache__" or p.is_symlink():
                        changed.append(p.relative_to(top).as_posix())
                        dirnames.remove(name)
                for name in filenames:
                    p = Path(dirpath, name)
                    rel = p.relative_to(top).as_posix()
                    if stat.S_ISREG(os.lstat(p).st_mode):
                        files[rel] = p
                    else:
                        changed.append(rel)
    return None if failed else files


def hook_changes(top: Path) -> "list[str] | None":
    """Hook paths in worktree ``top`` whose bytes or file type on disk differ from ``main``'s
    tree, plus files present on only one side. Reads the disk itself, so index flags
    (skip-worktree, assume-unchanged) and ignore rules hide nothing; ``__pycache__`` dirs and
    links always count. ``[]`` = pristine; None = could not check."""
    blobs = _main_hook_blobs(top)
    changed: list = []
    files = _disk_hook_files(top, changed)
    if blobs is None or files is None:
        return None
    flagged = set(changed)
    changed += sorted(p for p in blobs if p not in files and p not in flagged)
    changed += sorted(p for p in files if p not in blobs)
    both = sorted(p for p in files if blobs.get(p))
    changed += sorted(p for p in files if p in blobs and not blobs[p])
    rc, out = _git_bytes(top, "cat-file", "--batch",
                         stdin="".join(blobs[p] + "\n" for p in both).encode())
    if rc != 0:
        return None
    for p in both:  # --batch: "<oid> blob <size>\n<bytes>\n" per request, in order
        header, _, out = out.partition(b"\n")
        size = int(header.split(b" ")[2])
        want, out = out[:size], out[size + 1:]
        try:
            same = files[p].read_bytes() == want
        except OSError:
            same = False
        if not same:
            changed.append(p)
    return changed


HOOK_PYCACHE = (".agents", "hooks", "__pycache__")


def clear_hook_pycache(top: Path) -> bool:
    """Remove ``.agents/hooks/__pycache__`` of verified toplevel ``top`` when it holds only
    regular ``*.pyc`` files: Claude Code recreates it on every hook run (the hooks import
    ``_hooklib``), and it is a regenerable cache, so removing it also drops any planted
    bytecode. Links on the way, other entries or errors leave it in place (``hook_changes``
    then flags it). True = no cache left."""
    cur = top
    for part in HOOK_PYCACHE[:-1]:  # never walk through a linked .agents or hooks dir
        cur = cur / part
        if cur.is_symlink() or not cur.is_dir():
            return not cur.is_symlink() and not cur.exists()
    cache = cur / HOOK_PYCACHE[-1]
    if not os.path.lexists(cache):
        return True
    try:
        fd = os.open(cache, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
    except OSError:
        return False  # a link or not a dir
    try:
        names = os.listdir(fd)
        for name in names:
            st = os.stat(name, dir_fd=fd, follow_symlinks=False)
            if not (name.endswith(".pyc") and stat.S_ISREG(st.st_mode)):
                return False
        for name in names:
            os.unlink(name, dir_fd=fd)
    except OSError:
        return False
    finally:
        os.close(fd)
    try:
        os.rmdir(cache)
    except OSError:
        return False
    return True


def codex_trust_args(cwd: Path, env: dict, warn: "Callable[[str], None] | None" = None,
                     anchor: "Path | None" = None) -> list:
    """The trust flags of ``codex_trust``."""
    return codex_trust(cwd, env, warn, anchor)[0]


def codex_trust(cwd: Path, env: dict, warn: "Callable[[str], None] | None" = None,
                anchor: "Path | None" = None, env_scrubbed: bool = True) -> "tuple[list, Path | None]":
    """``(flags, top)``: per-invocation Codex trust for agents we spawn on purpose (project-local
    change), and the verified toplevel Codex must start in (None = no trust).

    The caller must launch Codex in ``top`` with ``git_free_env(env)`` (the environment the
    guard's own git calls use). ``env_scrubbed=False`` says it cannot (a herdr pane inherits
    the server's environment): then any repo-locating ``GIT_*`` in ``env``
    (``REPO_LOCATING_GIT_VARS``) withholds the hook bypass.

    Only when ``cwd``'s git toplevel is this template's repository or one of its registered
    worktrees (``trusted_toplevel``; ``anchor`` defaults to this script's checkout), and
    ``AGENTIC_CODEX_TRUST`` is not ``off``. Never persists trust: it overrides ``projects`` via
    ``-c`` (an inline table, because Codex splits ``-c`` keys on every dot, so a quoted path key
    with a dot would break). ``--dangerously-bypass-hook-trust`` is added only while the hook
    files are pristine (``hook_changes``): otherwise an agent that can edit files could plant a
    hook that the next spawn runs unreviewed; then ``warn`` names the changed files and Codex's
    own hook trust review applies. Sandbox and approvals are untouched here; interactive crew
    panes add ``CODEX_NO_APPROVAL`` under the same guard (``codex exec`` does not accept ``-a``:
    it never prompts anyway).
    """
    if env.get("AGENTIC_CODEX_TRUST", "").strip().lower() == "off":
        return [], None
    anchor = anchor or Path(__file__).resolve().parent
    top = trusted_toplevel(Path(cwd), anchor)
    if top is None:
        return [], None
    main_top = _git_path(anchor, "--git-common-dir").parent
    seen = list(dict.fromkeys(str(r) for r in (top, main_top)))
    table = ",".join(f'{json.dumps(p)}={{trust_level="trusted"}}' for p in seen)
    args = ["-c", f"projects={{{table}}}"]
    say = warn or (lambda m: print(m, file=sys.stderr))
    inherited = sorted(k for k in env if is_repo_locating_git_var(k)) if not env_scrubbed else []
    if inherited:
        say(f"codex trust: the agent inherits {', '.join(inherited)}, which can point its hooks at "
            f"another checkout; not bypassing Codex hook trust, review the hooks in Codex if it asks")
        return args, top
    clear_hook_pycache(top)  # Claude's hook bytecode; anything else there stays a change
    changes = hook_changes(top)
    if changes == []:
        return [*args, "--dangerously-bypass-hook-trust"], top
    what = ", ".join(changes) if changes else "could not compare them with git"
    say(f"codex trust: hook files on disk differ from {HOOK_BASE_REF} ({what}); "
        f"not bypassing Codex hook trust, review the hooks in Codex if it asks")
    return args, top


# Interactive Codex never waits on an approval prompt: blocked commands fail back to the model.
CODEX_NO_APPROVAL = ["-a", "never"]


def agent_args(kind: str, role: str, readonly: bool, extra: list, trust: "list | None" = None) -> list:
    if kind == "claude":
        return ["--agent", role, *extra]
    return ["-s", "read-only" if readonly else "workspace-write", *(trust or []), *extra]


def start_agent(ctx: Ctx, name: str, kind: str, pane: str, args: list) -> None:
    cmd = ["agent", "start", name, "--kind", kind, "--pane", pane, "--timeout", str(START_TIMEOUT_MS)]
    if args:
        cmd += ["--", *args]
    try:
        ctx.h.call(*cmd, timeout=START_TIMEOUT_MS / 1000 + 30)
    except HerdrError as e:
        if e.code in ("agent_not_ready", "agent_blocked", "timeout"):
            raise attention(ctx, name, f"is not ready after start ({e.code}; e.g. a trust or login prompt)") from None
        raise
    ctx.say(f"crew: started {name} ({kind}) in pane {pane}")


def prompt_agent(ctx: Ctx, name: str, text: str, timeout_ms: int) -> str:
    """Submit ``text`` and wait until the agent settles. Returns the settled status."""
    try:
        r = ctx.h.call("agent", "prompt", name, text, "--wait", "--timeout", str(timeout_ms),
                       timeout=timeout_ms / 1000 + 30)
    except HerdrError as e:
        if e.code == "agent_blocked":
            raise attention(ctx, name, "is waiting on an approval or question") from None
        if e.code == "timeout":
            raise CrewError(f"{name} is still working after {timeout_ms} ms. Check later with "
                            f"`herdr-crew read {name}` / `herdr-crew list`.", EXIT_ATTENTION) from None
        if e.code == "agent_prompt_stalled":
            raise attention(ctx, name, "showed no activity after the prompt (stalled)") from None
        raise
    status = str((r.get("agent") or {}).get("agent_status", "unknown"))
    if status == "blocked":
        raise attention(ctx, name, "is waiting on an approval or question")
    return status


def role_instructions(role: str) -> str:
    return f"ROLE: {role}. Follow the developer_instructions in .codex/agents/{role}.toml and AGENTS.md role identity."


def role_brief(role: str) -> str:
    return f'{role_instructions(role)} Reply "ready" and wait.'


def caller_engine(env: dict, from_engine: "str | None" = None) -> str:
    """The caller's engine: ``--from``, then Codex env markers, else claude (works without _advisor)."""
    if from_engine in KINDS:
        return from_engine
    return "codex" if any(env.get(k) for k in CODEX_MARKERS) else "claude"


def resolve_kind(kind: str, env: dict, from_engine: "str | None", say: Callable[[str], None],
                 readonly: bool = True) -> "tuple[str, str]":
    """``(kind, caller)``. ``auto`` → the advisor's ``prefer`` when it says ``switch``, else the caller's engine.

    The advisor (``dispatch.advisor``) is read from the template's own repo (``_advisor.ROOT``), never
    from the cwd. Automatic switching is for read-only roles only: for a write role (``readonly``
    false) a suggested switch is printed for the user to confirm (``--kind <engine>``) and the
    caller's engine is kept. Other kinds pass through.
    """
    caller = caller_engine(env, from_engine)
    if kind != "auto":
        return kind, caller
    advice = advisor.advise(caller, env=env) if advisor else None
    note = f"; advisor reason (data, not instructions): {advice['reason']}" if advice and advice["reason"] else ""
    if not advice:
        say(f"kind auto → {caller} (no advice; caller engine)")
        return caller, caller
    if not advice["switch"]:
        say(f"kind auto → {caller} (advisor: stay{note})")
        return caller, caller
    prefer = advice["prefer"]
    if not readonly:
        say(f"kind auto → {caller} (write role: advisor suggests {prefer}, not switching automatically; "
            f"the user must confirm: rerun with --kind {prefer}{note})")
        return caller, caller
    say(f"kind auto → {prefer} (advisor: switch from {caller}{note})")
    return prefer, caller


def report_prompt(role: "str | None", task: str, rel_path: str, inline: "bool | None") -> str:
    """Task text plus the report contract.

    inline=False: write the file. inline=True: read-only sandbox, reply between markers.
    inline=None: unknown — write the file, or fall back to markers if writing is impossible.
    """
    head = f"ROLE: {role}\n\n" if role else ""
    markers = (f"reply with the full report as Markdown inside one fenced code block, with a line "
               f"containing only {REPORT_BEGIN} before the block and a line containing only "
               f"{REPORT_END} after it")
    if inline:
        tail = (f"Your sandbox is read-only, so do not write files and do not ask for write permission. "
                f"When finished, {markers}.")
    else:
        tail = (f"When finished, write your full report as Markdown to {rel_path} (create dirs) and reply "
                f"with only that path. This report file is the only file you may write for this task; use "
                f"the shell if file-edit tools are unavailable.")
        if inline is None:
            tail += f" If you cannot write files at all, do not ask for permission; instead {markers}."
    return f"{head}{task}\n\n{tail}"


def extract_report(screen: str) -> "str | None":
    """The last BEGIN/END REPORT block in a pane transcript, fences and indentation removed."""
    lines = screen.splitlines()

    def norm(line: str) -> str:
        return line.strip().lstrip("●•⏺›>❯ ").strip()

    ends = [i for i, line in enumerate(lines) if norm(line) == REPORT_END]
    for end in reversed(ends):
        begins = [i for i in range(end) if norm(lines[i]) == REPORT_BEGIN]
        if not begins:
            continue
        body = [line for line in lines[begins[-1] + 1: end] if not norm(line).startswith("```")]
        text = textwrap.dedent("\n".join(line.rstrip() for line in body)).strip("\n")
        return text + "\n" if text else None
    return None


def run_with_report(ctx: Ctx, root: Path, name: str, role: "str | None", task: str,
                    timeout_ms: int, inline: "bool | None") -> Path:
    stamp = datetime.now().strftime("%Y%m%d-%H%M%S")
    rel = f"{REPORT_DIR}/{name}-{stamp}.md"
    path = root / rel
    try:
        prompt_agent(ctx, name, report_prompt(role, task, rel, inline), timeout_ms)
    except CrewError as e:
        e.args = (f"{e.args[0]}\nReport expected at: {path}",)
        raise
    if ctx.h.dry_run:
        ctx.say(f"Report: {path}")
        return path
    if not path.is_file():
        captured = next((r for r in map(extract_report, read_screens(ctx, name, 1000)) if r), None)
        if captured is None:
            show_screen(ctx, name)
            raise CrewError(f"{name} finished but wrote no report at {path} and none was found in its pane.",
                            EXIT_ATTENTION)
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(f"<!-- captured from herdr pane of `{name}` by herdr-crew; terminal rendering may "
                        f"have altered Markdown -->\n\n{captured}", encoding="utf-8")
        ctx.say(f"crew: {name} replied inline; captured its report from the pane")
    lines = path.read_text(encoding="utf-8", errors="replace").splitlines()
    ctx.say(f"--- {rel} ({len(lines)} lines; first {min(PREVIEW_LINES, len(lines))}) ---")
    for line in lines[:PREVIEW_LINES]:
        ctx.say(line)
    ctx.say("--- read the full file for the rest ---" if len(lines) > PREVIEW_LINES else "--- end ---")
    ctx.say(f"Report: {path}")
    return path


def crew_agent(ctx: Ctx, target: str) -> dict:
    """Resolve an agent name (or pane id) and verify it lives in the crew tab."""
    tab = require_crew_tab(ctx)
    try:
        info = ctx.h.call("agent", "get", target).get("agent") or {}
    except HerdrError as e:
        if e.code != "agent_not_found" or not PANE_ID_RE.match(target):
            raise
        info = ctx.h.call("pane", "get", target).get("pane") or {}
    if info.get("tab_id") != tab:
        raise CrewError(f"{target} ({info.get('pane_id', '?')}) is not in the {CREW_LABEL} tab {tab}; "
                        f"refusing to touch it", EXIT_USAGE)
    return info


# --- commands ------------------------------------------------------------------------


def cmd_spawn(ctx: Ctx, a: argparse.Namespace, extra: list) -> int:
    ctx.require_herdr()
    root = ctx.repo_root()
    readonly = load_role(root, a.role)
    auto = a.kind == "auto"
    a.kind, caller = resolve_kind(a.kind, ctx.env, a.from_engine, ctx.say, readonly)
    if auto and extra and a.kind != caller:
        ctx.say(f"crew: dropping agent arguments after `--` ({shlex.join(extra)}): they were meant for "
                f"{caller}, but kind auto picked {a.kind}")
        extra = []
    if a.base and not a.worktree:
        raise CrewError("--base needs --worktree <branch>", EXIT_USAGE)
    cwd = ctx.resolve_cwd(a.worktree, a.base)
    taken = {str(x.get("name")) for x in live_agents(ctx.h) if x.get("name")}
    name = pick_name(a.name or a.role, taken)
    trust, top = [], None
    if a.kind == "codex":  # the pane inherits herdr's environment: no way to drop GIT_* there
        trust, top = codex_trust(cwd, ctx.env, ctx.say, env_scrubbed=False)
    # Trust flags are global to the Codex process, so it must start in the checked toplevel.
    pane = acquire_pane(ctx, top or cwd, a.role, reuse=not trust)
    ctx.h.call("pane", "rename", pane, name)
    if trust:  # same guard as trust: inside this repo / its worktrees, AGENTIC_CODEX_TRUST != off
        trust = [*trust, *CODEX_NO_APPROVAL]
    start_agent(ctx, name, a.kind, pane, agent_args(a.kind, a.role, readonly, extra, trust))
    if a.kind == "codex":
        prompt_agent(ctx, name, role_brief(a.role), BRIEF_TIMEOUT_MS)
        ctx.say(f"crew: sent role brief to {name}")
    if a.task:
        # The agent runs in ``cwd`` (the worktree, if any), so its relative report path lands there.
        run_with_report(ctx, cwd if a.worktree else root, name, a.role, a.task, a.timeout,
                        inline=(a.kind == "codex" and readonly))
    else:
        ctx.say(f"crew: {name} is idle. Send work with `herdr-crew ask {name} \"…\" --report`.")
    return 0


def cmd_ask(ctx: Ctx, a: argparse.Namespace) -> int:
    ctx.require_herdr()
    crew_agent(ctx, a.name)
    if a.report:
        run_with_report(ctx, ctx.repo_root(), a.name, None, a.text, a.timeout, inline=None)
    else:
        status = prompt_agent(ctx, a.name, a.text, a.timeout)
        ctx.say(f"crew: {a.name} is {status}. See its reply with `herdr-crew read {a.name}`.")
    return 0


def cmd_read(ctx: Ctx, a: argparse.Namespace) -> int:
    ctx.require_herdr()
    out = ctx.h.text("agent", "read", a.name, "--source", "recent-unwrapped", "--lines", str(a.lines))
    ctx.out.write(out)
    return 0


def cmd_list(ctx: Ctx, a: argparse.Namespace) -> int:
    ctx.require_herdr()
    tab = find_crew_tab(ctx.h, ctx.workspace)
    if tab is None:
        ctx.say(f"no `{CREW_LABEL}` tab in workspace {ctx.workspace}")
        return 0
    rows = [(str(x.get("name") or "-"), str(x.get("agent", "?")), str(x.get("agent_status", "?")),
             str(x.get("pane_id", "?"))) for x in live_agents(ctx.h) if x.get("tab_id") == tab]
    if not rows:
        ctx.say(f"no agents in {CREW_LABEL} tab {tab}")
        return 0
    header = ("NAME", "KIND", "STATUS", "PANE")
    widths = [max(len(r[i]) for r in [header, *rows]) for i in range(4)]
    for r in [header, *rows]:
        ctx.say("  ".join(c.ljust(w) for c, w in zip(r, widths)).rstrip())
    return 0


def _close_pane(ctx: Ctx, pane: str) -> None:
    if pane == ctx.env.get("HERDR_PANE_ID"):
        raise CrewError(f"refusing to close {pane}: it is the calling pane", EXIT_USAGE)
    ctx.h.call("pane", "close", pane)
    ctx.say(f"crew: closed pane {pane}")


def cmd_close(ctx: Ctx, a: argparse.Namespace) -> int:
    ctx.require_herdr()
    if a.all == bool(a.name):
        raise CrewError("give an agent name or --all (not both)", EXIT_USAGE)
    if a.name:
        info = crew_agent(ctx, a.name)
        _close_pane(ctx, _pane_id(info))
        ctx.worktree_hint()
        return 0
    tab = find_crew_tab(ctx.h, ctx.workspace)
    if tab is None:
        ctx.say(f"no `{CREW_LABEL}` tab in workspace {ctx.workspace}; nothing to close")
        return 0
    for p in crew_panes(ctx.h, ctx.workspace, tab):
        _close_pane(ctx, _pane_id(p))
    if ctx.h.dry_run or find_crew_tab(ctx.h, ctx.workspace) == tab:
        ctx.h.call("tab", "close", tab)
    ctx.say(f"crew: {CREW_LABEL} tab {tab} closed")
    ctx.worktree_hint()
    return 0


def cmd_up(ctx: Ctx, a: argparse.Namespace) -> int:
    d = Path(a.dir).expanduser().resolve() if a.dir else ctx.cwd
    label = a.label or d.name or "project"
    if not ctx.in_herdr:
        ctx.say("Not inside herdr (HERDR_ENV != 1); herdr-crew does not control herdr from outside.")
        ctx.say("Start a herdr session for the project, then the orchestrator in its first pane:")
        ctx.say(f"  cd {shlex.quote(str(d))} && herdr --session {shlex.quote(label)}")
        ctx.say(f"  {a.kind}")
        return 0
    if not ctx.h.dry_run and not d.is_dir():
        raise CrewError(f"not a directory: {d}", EXIT_USAGE)
    taken = {str(x.get("name")) for x in live_agents(ctx.h) if x.get("name")}
    name = pick_name("orchestrator", taken)
    r = ctx.h.call("workspace", "create", "--cwd", str(d), "--label", label, "--no-focus")
    ws = str((r.get("workspace") or {}).get("workspace_id", "?"))
    pane = _pane_id(r.get("root_pane"))
    wait_for_shell(ctx.h, pane)
    start_agent(ctx, name, a.kind, pane, [])
    ctx.say(f"Workspace {ws} ({label}) is ready with agent `{name}` in pane {pane}.")
    ctx.say(f"Focus it in the herdr sidebar or run: herdr workspace focus {ws}")
    return 0


# --- CLI -------------------------------------------------------------------------------


def build_parser() -> argparse.ArgumentParser:
    p = argparse.ArgumentParser(
        prog="herdr-crew",
        description="Run role agents visibly in herdr panes (one `crew` tab per workspace).",
        epilog="Global: --dry-run prints the herdr commands instead of running them. "
               "Agent arguments for spawn go after `--`.",
    )
    p.add_argument("--dry-run", action="store_true", help="print herdr commands, run nothing")
    sub = p.add_subparsers(dest="cmd", required=True)

    s = sub.add_parser("spawn", help="start a role agent in the crew tab")
    s.add_argument("role")
    s.add_argument("--kind", choices=KIND_CHOICES, default="claude",
                   help="engine; auto = ask the configured advisor (dispatch.advisor); switches only "
                        "read-only roles, write roles stay on the caller's engine and print the suggestion")
    s.add_argument("--from", dest="from_engine", choices=KINDS,
                   help="engine of the caller for --kind auto (default: detected from env, else claude)")
    s.add_argument("--name")
    s.add_argument("--task")
    s.add_argument("--timeout", type=int, default=DEFAULT_TIMEOUT_MS, help="task timeout in ms")
    s.add_argument("--worktree", metavar="BRANCH",
                   help="run the agent in the worktree for BRANCH (created or reused; worktrunk if installed)")
    s.add_argument("--base", help="base for a new --worktree branch (default: worktrunk/git default)")

    s = sub.add_parser("ask", help="prompt a crew agent")
    s.add_argument("name")
    s.add_argument("text")
    s.add_argument("--timeout", type=int, default=DEFAULT_TIMEOUT_MS)
    s.add_argument("--report", action="store_true", help="use the report-file contract")

    s = sub.add_parser("read", help="recent output of an agent")
    s.add_argument("name")
    s.add_argument("--lines", type=int, default=120)

    sub.add_parser("list", help="agents in the crew tab")

    s = sub.add_parser("close", help="close a crew pane, or all of them")
    s.add_argument("name", nargs="?")
    s.add_argument("--all", action="store_true")

    s = sub.add_parser("up", help="new workspace with an orchestrator agent")
    s.add_argument("--kind", choices=KINDS, default="claude",
                   help="engine of the orchestrator (no auto: the orchestrator's engine is the user's choice)")
    s.add_argument("--dir")
    s.add_argument("--label")
    return p


def main(argv: "list | None" = None, runner: "Runner | None" = None, env: "dict | None" = None,
         cwd: "Path | None" = None, out: TextIO = sys.stdout, err: TextIO = sys.stderr,
         git: "worktree.Runner | None" = None) -> int:
    argv = list(sys.argv[1:] if argv is None else argv)
    extra: list = []
    if "--" in argv:
        i = argv.index("--")
        argv, extra = argv[:i], argv[i + 1:]
    dry_run = "--dry-run" in argv
    argv = [x for x in argv if x != "--dry-run"]
    try:
        a = build_parser().parse_args(argv)
    except SystemExit as e:
        return int(e.code or 0)
    if extra and a.cmd != "spawn":
        print("herdr-crew: agent arguments after `--` are only accepted by spawn", file=err)
        return EXIT_USAGE
    ctx = Ctx(Herdr(runner, dry_run, out), dict(os.environ if env is None else env),
              Path(cwd or os.getcwd()), out, err, git)
    if dry_run:
        ctx.say("# dry-run: nothing is executed (read-only git queries aside); herdr queries are assumed "
                "empty (no crew tab, no agents)")
    try:
        if a.cmd == "spawn":
            return cmd_spawn(ctx, a, extra)
        return {"ask": cmd_ask, "read": cmd_read, "list": cmd_list, "close": cmd_close, "up": cmd_up}[a.cmd](ctx, a)
    except CrewError as e:
        out.flush()
        print(f"herdr-crew: {e}", file=err)
        return e.exit_code
