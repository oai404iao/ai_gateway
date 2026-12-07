#!/usr/bin/env python3
"""Enforce repository CI workflow invariants (SHA-pinned external actions, no PR cache writes)."""

from __future__ import annotations

import re
import sys
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parent.parent
WORKFLOWS_DIR = REPO_ROOT / ".github" / "workflows"
USES_RE = re.compile(r"^\s*-?\s*uses:\s*([^\s#]+)")
SHA_PIN_RE = re.compile(r"@[0-9a-f]{40}$")


def main() -> int:
    errors: list[str] = []
    workflows = sorted(WORKFLOWS_DIR.glob("*.yml"))
    for wf in workflows:
        text = wf.read_text(encoding="utf-8")
        rel = wf.relative_to(REPO_ROOT)
        is_pr = bool(re.search(r"^\s*pull_request\b", text, re.MULTILINE))
        for lineno, line in enumerate(text.splitlines(), 1):
            m = USES_RE.match(line)
            if m:
                ref = m.group(1).strip("'\"")
                if not ref.startswith("./") and not SHA_PIN_RE.search(ref):
                    errors.append(f"{rel}:{lineno}: unpinned external action '{ref}'")
            if is_pr and re.search(r"^\s*cache-to\s*:\s*(?!\$\{\{)\S+", line):
                errors.append(f"{rel}:{lineno}: pull_request workflow must gate cache-to behind a non-PR expression")

    if errors:
        print("CI guard validation failed:", file=sys.stderr)
        for err in errors:
            print(f"- {err}", file=sys.stderr)
        return 1

    print(f"CI guard validation passed ({len(workflows)} workflow files)")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
