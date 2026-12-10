#!/usr/bin/env python3
"""Gate dangerous git commands (Cursor beforeShellExecution / Claude+Codex PreToolUse Bash).

Usage: block-dangerous-git.py --client cursor|claude|codex  (JSON payload on stdin)
"""

from __future__ import annotations

import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

import _hooklib as hl  # noqa: E402


def main() -> None:
    client = hl.parse_client(sys.argv[1:])
    data = hl.read_payload()
    if data is None:
        hl.respond_tool(client, "allow")

    verdict = hl.check_git(hl.shell_command(client, data))
    if verdict is None:
        hl.respond_tool(client, "allow")
    decision, user_message, agent_message = verdict
    hl.respond_tool(client, decision, user_message, agent_message)


if __name__ == "__main__":
    main()
