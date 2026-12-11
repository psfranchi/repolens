"""Clean-tree guard of scripts/release-build.sh.

Run: python3 -m unittest discover scripts/tests
Uses a fake `git` on PATH in a temp dir; never builds nor touches this checkout.
"""

from __future__ import annotations

import os
import subprocess
import tempfile
import unittest
from pathlib import Path

SCRIPT = Path(__file__).resolve().parent.parent / "release-build.sh"


def fake_git(bindir: Path, status_body: str) -> None:
    git = bindir / "git"
    git.write_text(
        "#!/bin/sh\n"
        'case "$1" in\n'
        '  rev-parse) echo "$FAKE_ROOT" ;;\n'
        f"  status) {status_body} ;;\n"
        "  *) exit 0 ;;\n"
        "esac\n"
    )
    git.chmod(0o755)


class ReleaseBuildGuard(unittest.TestCase):
    def run_script(self, status_body: str) -> tuple[subprocess.CompletedProcess, Path]:
        tmp = Path(tempfile.mkdtemp())
        self.addCleanup(subprocess.run, ["rm", "-rf", str(tmp)])
        bindir, root, dist = tmp / "bin", tmp / "root", tmp / "dist"
        bindir.mkdir()
        root.mkdir()
        fake_git(bindir, status_body)
        env = {**os.environ, "PATH": f"{bindir}:{os.environ['PATH']}",
               "FAKE_ROOT": str(root), "DIST_DIR": str(dist)}
        res = subprocess.run(["bash", str(SCRIPT), "v0.0.1"], env=env,
                             capture_output=True, text=True)
        return res, dist

    def test_status_error_fails_closed(self) -> None:
        res, dist = self.run_script("exit 128")
        self.assertEqual(res.returncode, 1, res.stderr)
        self.assertIn("git status failed", res.stderr)
        self.assertFalse(dist.exists())

    def test_dirty_tree_refused(self) -> None:
        res, dist = self.run_script("echo ' M a.go'")
        self.assertEqual(res.returncode, 1, res.stderr)
        self.assertIn("dirty", res.stderr)
        self.assertFalse(dist.exists())


if __name__ == "__main__":
    unittest.main()
