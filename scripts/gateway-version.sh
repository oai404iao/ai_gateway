#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."
python3 - <<'PY'
from pathlib import Path
import re

source = Path("cmd/gateway/main.go").read_text(encoding="utf-8")
versions = re.findall(r'^const version = "([^"]+)"$', source, re.MULTILINE)
if len(versions) != 1:
    raise SystemExit("cmd/gateway/main.go must declare exactly one release version")
print(versions[0])
PY
