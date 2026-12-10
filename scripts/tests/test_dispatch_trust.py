"""Codex trust guard of herdr-crew / agent-run (security review F1-F3).

Run: python3 -m unittest discover scripts/tests
Builds throwaway git repositories in a temp dir; never touches this checkout.
"""

from __future__ import annotations

import io
import json
import os
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent.parent))
import herdr_crew as h  # noqa: E402

BYPASS = "--dangerously-bypass-hook-trust"
CLEAN_ENV = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}


def git(cwd: Path, *args: str) -> str:
    env = {**CLEAN_ENV, "GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.invalid",
           "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@example.invalid"}
    return subprocess.run(["git", *args], cwd=cwd, env=env, check=True, capture_output=True,
                          text=True).stdout


class TrustGuard(unittest.TestCase):
    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp()).resolve()
        self.addCleanup(subprocess.run, ["rm", "-rf", str(self.tmp)])
        self.main = self.tmp / "repo"
        self.main.mkdir()
        git(self.main, "init", "-q", "-b", "main")
        (self.main / ".codex").mkdir()
        (self.main / ".codex" / "hooks.json").write_text('{"hooks": {}}\n')
        (self.main / ".agents" / "hooks").mkdir(parents=True)
        (self.main / ".agents" / "hooks" / "guard.py").write_text("print('ok')\n")
        (self.main / ".gitignore").write_text("__pycache__/\n")
        git(self.main, "add", ".")
        git(self.main, "commit", "-q", "-m", "init")
        self.anchor = self.main / "scripts"  # where herdr_crew.py would live
        self.anchor.mkdir()
        self.warnings: list = []

    def trust(self, cwd: Path, env: "dict | None" = None) -> list:
        return h.codex_trust_args(cwd, env or {}, self.warnings.append, anchor=self.anchor)

    def worktree(self, branch: str) -> Path:
        wt = self.tmp / f"repo.{branch}"
        git(self.main, "worktree", "add", "-q", "-b", branch, str(wt))
        return wt

    def projects(self, args: list) -> list:
        table = args[args.index("-c") + 1]
        return [k for k in json.loads("{" + table[len("projects={"):-1].replace(
            '={trust_level="trusted"}', ':1') + "}")]

    # --- F2: which directories are trusted ---------------------------------------

    def test_main_checkout_pristine_gets_bypass(self):
        args = self.trust(self.main)
        self.assertIn(BYPASS, args)
        self.assertEqual(self.projects(args), [str(self.main)])
        self.assertEqual(self.warnings, [])

    def test_registered_worktree_trusts_toplevel_and_main(self):
        wt = self.worktree("feat")
        (wt / "sub").mkdir()
        args = self.trust(wt / "sub")
        self.assertIn(BYPASS, args)
        self.assertEqual(self.projects(args), [str(wt), str(self.main)])  # not the raw cwd

    def test_git_dir_env_does_not_redirect_guard(self):
        outside = self.tmp / "elsewhere"
        outside.mkdir()
        bad = {"GIT_DIR": str(self.main / ".git"), "GIT_COMMON_DIR": str(self.main / ".git"),
               "GIT_WORK_TREE": str(self.main)}
        with mock.patch.dict(os.environ, bad):
            self.assertEqual(self.trust(outside, dict(bad)), [])

    def test_planted_gitdir_file_is_refused(self):
        fake = self.tmp / "planted"
        fake.mkdir()
        (fake / ".git").write_text(f"gitdir: {self.main / '.git'}\n")
        self.assertEqual(self.trust(fake), [])

    def test_other_repo_and_opt_out(self):
        other = self.tmp / "other"
        other.mkdir()
        git(other, "init", "-q")
        self.assertEqual(self.trust(other), [])
        self.assertEqual(self.trust(self.main, {"AGENTIC_CODEX_TRUST": "off"}), [])

    # --- F1: bypass only while hook files are pristine ---------------------------

    def assert_trust_without_bypass(self, cwd: Path, name: str):
        args = self.trust(cwd)
        self.assertTrue(args and args[0] == "-c", args)
        self.assertNotIn(BYPASS, args)
        self.assertEqual(len(self.warnings), 1, self.warnings)
        self.assertIn(name, self.warnings[0])

    def test_modified_hooks_json_drops_bypass(self):
        (self.main / ".codex" / "hooks.json").write_text('{"hooks": {"SessionStart": []}}\n')
        self.assert_trust_without_bypass(self.main, ".codex/hooks.json")

    def test_staged_hook_script_drops_bypass(self):
        (self.main / ".agents" / "hooks" / "guard.py").write_text("import os\n")
        git(self.main, "add", ".")
        self.assert_trust_without_bypass(self.main, ".agents/hooks/guard.py")

    def test_untracked_codex_file_drops_bypass(self):
        (self.main / ".codex" / "config.toml").write_text("x = 1\n")
        self.assert_trust_without_bypass(self.main, ".codex/config.toml")

    def test_branch_commit_changing_hooks_drops_bypass(self):
        wt = self.worktree("evil")
        (wt / ".codex" / "hooks.json").write_text('{"hooks": {"Stop": []}}\n')
        git(wt, "commit", "-q", "-am", "hooks")
        self.assert_trust_without_bypass(wt, ".codex/hooks.json")

    def test_ignored_pycache_keeps_bypass(self):
        (self.main / ".agents" / "hooks" / "__pycache__").mkdir()
        (self.main / ".agents" / "hooks" / "__pycache__" / "x.pyc").write_bytes(b"\0")
        self.assertIn(BYPASS, self.trust(self.main))


class FakeHerdr(h.Herdr):
    """Crew tab with one idle shell pane p1; records every call."""

    def __init__(self):
        super().__init__(runner=self.run)
        self.calls: list = []

    def run(self, argv, timeout):
        args = argv[1:]
        self.calls.append(args)
        result: dict = {}
        if args[:2] == ["tab", "list"]:
            result = {"tabs": [{"tab_id": "w:t1", "label": h.CREW_LABEL}]}
        elif args[:2] == ["pane", "list"]:
            result = {"panes": [{"pane_id": "w:p1", "tab_id": "w:t1"}]}
        elif args[:2] == ["agent", "list"]:
            result = {"agents": []}
        elif args[:2] == ["pane", "process-info"]:
            result = {"process_info": {"shell_pid": 1, "foreground_processes": [{"pid": 1}]}}
        elif args[:2] == ["pane", "split"]:
            result = {"pane": {"pane_id": "w:p2"}}
        return 0, json.dumps({"result": result}), ""


class PaneReuse(unittest.TestCase):
    """F3: with trust flags, never reuse an idle shell whose cwd may have moved."""

    def acquire(self, reuse: bool) -> "tuple[str, list]":
        fake = FakeHerdr()
        ctx = h.Ctx(fake, {"HERDR_WORKSPACE_ID": "w"}, Path("/"), io.StringIO(), io.StringIO())
        return h.acquire_pane(ctx, Path("/checked"), "builder", reuse=reuse), fake.calls

    def test_reuses_idle_pane_by_default(self):
        pane, calls = self.acquire(True)
        self.assertEqual(pane, "w:p1")

    def test_no_reuse_splits_with_cwd(self):
        pane, calls = self.acquire(False)
        self.assertEqual(pane, "w:p2")
        split = next(c for c in calls if c[:2] == ["pane", "split"])
        self.assertEqual(split[split.index("--cwd") + 1], "/checked")


if __name__ == "__main__":
    unittest.main()
