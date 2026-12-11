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

    # --- round 2 #1: bytes and file types on disk, whatever the index says ----------

    def test_pyc_only_pycache_is_removed_and_keeps_bypass(self):
        # Claude Code's hook runs recreate it; it is a cache, so the guard removes it.
        cache = self.main / ".agents" / "hooks" / "__pycache__"
        cache.mkdir()
        (cache / "_hooklib.cpython-312.pyc").write_bytes(b"\0")
        (cache / "guard.cpython-312.pyc").write_bytes(b"\0")
        self.assertIn(BYPASS, self.trust(self.main))
        self.assertFalse(os.path.lexists(cache))
        self.assertEqual(self.warnings, [])

    def test_pycache_with_other_file_drops_bypass(self):
        cache = self.main / ".agents" / "hooks" / "__pycache__"
        cache.mkdir()
        (cache / "x.pyc").write_bytes(b"\0")
        (cache / "evil.py").write_text("print('x')\n")
        self.assert_trust_without_bypass(self.main, "__pycache__")
        self.assertTrue((cache / "x.pyc").exists())  # left alone

    def test_pycache_with_linked_pyc_drops_bypass(self):
        cache = self.main / ".agents" / "hooks" / "__pycache__"
        cache.mkdir()
        target = self.tmp / "keep.pyc"
        target.write_bytes(b"\0")
        (cache / "x.pyc").symlink_to(target)
        self.assert_trust_without_bypass(self.main, "__pycache__")
        self.assertTrue(target.exists())

    def test_pycache_symlink_drops_bypass(self):
        real = self.tmp / "cache-real"
        real.mkdir()
        (real / "x.pyc").write_bytes(b"\0")
        (self.main / ".agents" / "hooks" / "__pycache__").symlink_to(real)
        self.assert_trust_without_bypass(self.main, "__pycache__")
        self.assertTrue((real / "x.pyc").exists())  # never followed

    def test_nested_pycache_still_drops_bypass(self):
        (self.main / ".agents" / "hooks" / "sub" / "__pycache__").mkdir(parents=True)
        (self.main / ".agents" / "hooks" / "sub" / "__pycache__" / "x.pyc").write_bytes(b"\0")
        self.assert_trust_without_bypass(self.main, "sub/__pycache__")

    def test_pycache_under_linked_hooks_dir_is_not_touched(self):
        real = self.tmp / "hooks-real"
        (self.main / ".agents" / "hooks").rename(real)
        (self.main / ".agents" / "hooks").symlink_to(real)
        (real / "__pycache__").mkdir()
        (real / "__pycache__" / "x.pyc").write_bytes(b"\0")
        self.assertFalse(h.clear_hook_pycache(self.main))
        self.assertTrue((real / "__pycache__" / "x.pyc").exists())
        self.assert_trust_without_bypass(self.main, ".agents/hooks")

    def test_skip_worktree_change_drops_bypass(self):
        git(self.main, "update-index", "--skip-worktree", ".agents/hooks/guard.py")
        (self.main / ".agents" / "hooks" / "guard.py").write_text("import os\n")
        self.assert_trust_without_bypass(self.main, ".agents/hooks/guard.py")

    def test_assume_unchanged_change_drops_bypass(self):
        git(self.main, "update-index", "--assume-unchanged", ".codex/hooks.json")
        (self.main / ".codex" / "hooks.json").write_text('{"hooks": {"Stop": []}}\n')
        self.assert_trust_without_bypass(self.main, ".codex/hooks.json")

    def test_ignored_extra_file_drops_bypass(self):
        (self.main / ".gitignore").write_text("__pycache__/\n*.local\n")
        (self.main / ".agents" / "hooks" / "x.local").write_text("evil\n")
        self.assert_trust_without_bypass(self.main, ".agents/hooks/x.local")

    def test_missing_hook_file_drops_bypass(self):
        (self.main / ".agents" / "hooks" / "guard.py").unlink()
        self.assert_trust_without_bypass(self.main, ".agents/hooks/guard.py")

    def test_symlinked_hook_file_drops_bypass(self):
        target = self.tmp / "guard.py"
        target.write_text("print('ok')\n")  # same bytes, but a link
        (self.main / ".agents" / "hooks" / "guard.py").unlink()
        (self.main / ".agents" / "hooks" / "guard.py").symlink_to(target)
        self.assert_trust_without_bypass(self.main, ".agents/hooks/guard.py")

    def test_symlinked_hook_dir_drops_bypass(self):
        real = self.tmp / "codex-real"
        (self.main / ".codex").rename(real)
        (self.main / ".codex").symlink_to(real)
        self.assert_trust_without_bypass(self.main, ".codex")

    def test_head_differs_but_disk_matches_main_keeps_bypass(self):
        # Only the bytes Codex would run count, not the branch history.
        wt = self.worktree("other")
        (wt / ".codex" / "hooks.json").write_text('{"hooks": {"Stop": []}}\n')
        git(wt, "commit", "-q", "-am", "hooks")
        (wt / ".codex" / "hooks.json").write_text('{"hooks": {}}\n')
        self.assertIn(BYPASS, self.trust(wt))

    # --- round 2 #2: launch env and cwd ------------------------------------------

    def test_trust_returns_verified_toplevel(self):
        wt = self.worktree("feat")
        (wt / "sub").mkdir()
        args, top = h.codex_trust(wt / "sub", {}, self.warnings.append, anchor=self.anchor)
        self.assertIn(BYPASS, args)
        self.assertEqual(top, wt)

    def test_unscrubbable_git_env_drops_bypass(self):
        # herdr panes inherit an environment we cannot clean: no bypass while GIT_* is set.
        args, top = h.codex_trust(self.main, {"GIT_WORK_TREE": "/elsewhere"}, self.warnings.append,
                                  anchor=self.anchor, env_scrubbed=False)
        self.assertNotIn(BYPASS, args)
        self.assertTrue(args)
        self.assertIn("GIT_WORK_TREE", self.warnings[0])

    def test_unscrubbable_repo_locating_git_env_drops_bypass(self):
        for var in ("GIT_DIR", "GIT_CONFIG_PARAMETERS", "GIT_CONFIG_KEY_0"):
            with self.subTest(var=var):
                warnings = []
                args, _ = h.codex_trust(self.main, {var: "x"}, warnings.append,
                                        anchor=self.anchor, env_scrubbed=False)
                self.assertNotIn(BYPASS, args)
                self.assertIn(var, warnings[0])

    def test_unscrubbable_harmless_git_env_keeps_bypass(self):
        # Claude Code sets GIT_EDITOR; it cannot change which repository git resolves.
        env = {"GIT_EDITOR": "true", "GIT_PAGER": "cat", "GIT_TERMINAL_PROMPT": "0"}
        args, top = h.codex_trust(self.main, env, self.warnings.append,
                                  anchor=self.anchor, env_scrubbed=False)
        self.assertIn(BYPASS, args)
        self.assertEqual(top, self.main)
        self.assertEqual(self.warnings, [])

    # --- round 2 #10: paths git prints are taken verbatim ------------------------

    def test_worktree_path_with_trailing_space_and_newline(self):
        for i, name in enumerate(("sp ", "nl\nx")):
            wt = self.tmp / name
            git(self.main, "worktree", "add", "-q", "-b", f"b{i}", str(wt))
            self.warnings.clear()
            args = self.trust(wt)
            self.assertIn(BYPASS, args, name)
            self.assertIn(str(wt), self.projects(args), name)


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


class AgentRunLaunch(unittest.TestCase):
    """Round 2 #2: agent-run starts Codex in the verified toplevel with GIT_* removed."""

    def test_codex_launch_env_and_cwd(self):
        import agent_run
        tmp = Path(tempfile.mkdtemp()).resolve()
        self.addCleanup(subprocess.run, ["rm", "-rf", str(tmp)])
        repo = tmp / "repo"
        (repo / ".agents" / "agents").mkdir(parents=True)
        (repo / ".agents" / "agents" / "explorer.md").write_text("---\nreadonly: true\n---\n")
        git(repo, "init", "-q", "-b", "main")
        (repo / "sub").mkdir()
        seen = {}
        real_run = subprocess.run

        def fake_run(argv, **kw):
            if argv[0] != "codex":
                return real_run(argv, **kw)
            seen.update(argv=argv, cwd=kw["cwd"], env=kw["env"])
            return subprocess.CompletedProcess(argv, 0)

        env = {**CLEAN_ENV, "GIT_DIR": str(tmp / "x"), "GIT_WORK_TREE": str(tmp)}
        with mock.patch.object(agent_run, "codex_trust", return_value=([], repo)), \
                mock.patch.object(agent_run.subprocess, "run", side_effect=fake_run):
            rc = agent_run.main(["explorer", "--kind", "codex", "--task", "t"], env=env,
                                cwd=repo / "sub", out=io.StringIO(), err=io.StringIO())
        self.assertEqual(rc, 0)
        self.assertEqual(Path(seen["cwd"]), repo)
        self.assertFalse([k for k in seen["env"] if k.startswith("GIT_")], seen["env"].keys())


class CrewLaunch(unittest.TestCase):
    """Round 2 #2: crew opens the Codex pane in the verified toplevel, not the raw cwd."""

    def test_spawn_uses_verified_top(self):
        fake = FakeHerdr()
        ctx = h.Ctx(fake, {"HERDR_ENV": "1", "HERDR_WORKSPACE_ID": "w"}, Path("/"), io.StringIO(),
                    io.StringIO())
        a = h.build_parser().parse_args(["spawn", "explorer", "--kind", "codex"])
        with mock.patch.object(h, "load_role", return_value=True), \
                mock.patch.object(ctx, "resolve_cwd", return_value=Path("/top/sub")), \
                mock.patch.object(ctx, "repo_root", return_value=Path("/top")), \
                mock.patch.object(h, "codex_trust", return_value=(["-c", "x"], Path("/top"))) as ct, \
                mock.patch.object(h, "prompt_agent", return_value="idle"):
            h.cmd_spawn(ctx, a, [])
        self.assertFalse(ct.call_args.kwargs.get("env_scrubbed", True))
        split = next(c for c in fake.calls if c[:2] == ["pane", "split"])
        self.assertEqual(split[split.index("--cwd") + 1], "/top")


if __name__ == "__main__":
    unittest.main()
