#!/usr/bin/env python3
"""Surface the newest open plan record at session start.

Claude+Codex SessionStart. Informational only: fails open (any error → exit 0,
no output) and prints nothing when no plan is open.

A plan record is ``<repo>/.agentic/plans/*.md`` (``_*`` skipped). It is open when
its first ``## Status`` table has a row whose state (2nd cell) is ``todo`` or
``doing``. Records without a Status table are ignored.

Usage: resume-plan.py --client claude|codex  (JSON payload on stdin)
"""

from __future__ import annotations

import os
import re
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent.parent  # .agents/hooks/ -> repo root
PLANS_REL = ".agentic/plans"
OPEN_STATES = ("todo", "doing")
MAX_ROWS = 8
MAX_CHARS = 1500
DATE_PREFIX = re.compile(r"^\d{4}-\d{2}-\d{2}")
SEPARATOR_ROW = re.compile(r"^\|[\s:\-|]+\|?$")


def _cells(line: str) -> list[str]:
    return [c.strip() for c in line.strip().strip("|").split("|")]


def _clean_state(cell: str) -> str:
    return cell.replace("*", "").replace("`", "").strip().lower()


def status_rows(text: str) -> list[tuple[str, str]] | None:
    """(phase, state) rows of the first ``## Status`` table, or None if there is none."""
    lines = text.splitlines()
    start = next(
        (i for i, line in enumerate(lines) if line.strip().lower() == "## status"), None
    )
    if start is None:
        return None
    table: list[str] = []
    for line in lines[start + 1 :]:
        stripped = line.strip()
        if stripped.startswith("|"):
            table.append(stripped)
        elif table or stripped.startswith("#"):
            break
    if len(table) < 2:
        return None
    rows = []
    for line in table[1:]:  # first line is the header
        if SEPARATOR_ROW.match(line):
            continue
        cells = _cells(line)
        if len(cells) >= 2:
            rows.append((cells[0], _clean_state(cells[1])))
    return rows


def title_of(text: str) -> str:
    for line in text.splitlines():
        if line.startswith("# "):
            return line[2:].strip()
    return ""


def _sort_key(path: Path) -> tuple[str, float, str]:
    m = DATE_PREFIX.match(path.name)
    return (m.group(0) if m else "", path.stat().st_mtime, path.name)


def open_plans(plans_dir: Path) -> list[tuple[Path, str, list[tuple[str, str]]]]:
    """Open plans, newest first: (path, title, open rows)."""
    if not plans_dir.is_dir():
        return []
    files = [p for p in plans_dir.glob("*.md") if p.is_file() and not p.name.startswith("_")]
    found = []
    for path in sorted(files, key=_sort_key, reverse=True):
        try:
            text = path.read_text(encoding="utf-8", errors="replace")
        except OSError:
            continue
        rows = status_rows(text)
        if not rows:
            continue
        open_rows = [(phase, state) for phase, state in rows if state in OPEN_STATES]
        if open_rows:
            found.append((path, title_of(text), open_rows))
    return found


def render(plans: list[tuple[Path, str, list[tuple[str, str]]]]) -> str:
    if not plans:
        return ""
    path, title, rows = plans[0]
    head = f"Open plan: {PLANS_REL}/{path.name}"
    lines = [f"{head} — {title}" if title else head]
    shown = "; ".join(f"{phase} ({state})" for phase, state in rows[:MAX_ROWS])
    if len(rows) > MAX_ROWS:
        shown += f"; +{len(rows) - MAX_ROWS} more"
    lines.append(f"Open: {shown}")
    if len(plans) > 1:
        lines.append(f"{len(plans) - 1} other open plan(s) in {PLANS_REL}/.")
    lines.append(
        "Read the file before continuing; update its Status table at each phase STOP "
        "(AGENTS.md lean workflow step 5)."
    )
    text = "\n".join(lines)
    if len(text) > MAX_CHARS:
        text = text[: MAX_CHARS - 1] + "…"
    return text


def main() -> None:
    sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
    import _hooklib as hl

    client = hl.parse_client(sys.argv[1:])
    hl.read_payload()  # consume stdin; the payload (source etc.) is not needed
    text = render(open_plans(ROOT / PLANS_REL))
    hl.respond_context(client, "SessionStart", text)


if __name__ == "__main__":
    try:
        main()
    except SystemExit:
        sys.exit(0)  # incl. argparse errors: always exit 0
    except Exception:  # noqa: BLE001 — informational hook: never block or error
        sys.exit(0)
