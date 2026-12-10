#!/usr/bin/env python3
"""Deny file writes/edits whose payload looks like a secret.

Cursor preToolUse (Write|StrReplace) / Claude PreToolUse (Write|Edit|MultiEdit) /
Codex PreToolUse (apply_patch).

Usage: scan-secrets-pretool.py --client cursor|claude|codex  (JSON payload on stdin)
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

    for chunk in hl.edit_payload_strings(client, data):
        if hl.has_secret(chunk):
            hl.respond_tool(
                client,
                "deny",
                user_message=(
                    "Blocked: secret-like material in the edit "
                    "(key/token/password pattern)."
                ),
                agent_message=(
                    "Secret-like material detected in edit. Remove credentials; "
                    "use env/secret manager. Do not retry with the secret inline."
                ),
            )

    hl.respond_tool(client, "allow")


if __name__ == "__main__":
    main()
