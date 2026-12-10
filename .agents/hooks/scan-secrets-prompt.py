#!/usr/bin/env python3
"""Block prompts that look like they contain secrets.

Cursor beforeSubmitPrompt / Claude+Codex UserPromptSubmit.

Usage: scan-secrets-prompt.py --client cursor|claude|codex  (JSON payload on stdin)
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
        hl.respond_prompt(client, block=False)

    prompt = data.get("prompt") or ""
    if not isinstance(prompt, str):
        prompt = str(prompt)

    if hl.has_secret(prompt):
        hl.respond_prompt(
            client,
            block=True,
            message="Possible secret in prompt — remove before sending.",
        )

    hl.respond_prompt(client, block=False)


if __name__ == "__main__":
    main()
