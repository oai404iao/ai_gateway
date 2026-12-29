#!/usr/bin/env bash
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$repo_root"

requested="${1:-}"
if [[ -z "$requested" ]]; then
    requested="$(git describe --tags --exact-match 2>/dev/null || true)"
fi
if [[ -z "$requested" ]]; then
    echo "usage: $0 <version-or-v-tag>" >&2
    exit 2
fi

tag="${requested#refs/tags/}"
version="${tag#v}"
if [[ ! "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$ ]]; then
    echo "invalid semantic version: $requested" >&2
    exit 1
fi

python3 - "$version" "$(bash scripts/gateway-version.sh)" <<'PY'
import json
import os
import pathlib
import re
import subprocess
import sys

version = sys.argv[1]
root = pathlib.Path(".")

checks = {
    "cmd/gateway/main.go version": sys.argv[2],
    "web/console/package.json version": json.loads(
        (root / "web/console/package.json").read_text(encoding="utf-8")
    )["version"],
}


def compose_config(env_file, compose_file, source=None):
    # Ignore host overrides and the private project .env when checking shipped defaults.
    env = {key: os.environ[key] for key in ("PATH", "HOME") if key in os.environ}
    return json.loads(subprocess.check_output(
        ["docker", "compose", "--env-file", env_file, "-f", compose_file,
         "config", "--format", "json"],
        env=env,
        input=source,
        text=True,
    ))


for compose_file in ("docker-compose.prd.yaml", "docker-compose.sqlite.yaml"):
    gateway = compose_config("/dev/null", compose_file)["services"]["gateway"]
    image_name = gateway["image"].rsplit("/", 1)[-1]
    checks[f"{compose_file} gateway image tag"] = (
        image_name.partition(":")[2] if "@" not in image_name else None
    )
    if compose_file == "docker-compose.prd.yaml":
        checks[f"{compose_file} gateway build VERSION"] = gateway["build"]["args"].get("VERSION")

env_example = "deploy/compose/env.example"
assignments = re.findall(
    r"^[^\S\r\n]*(?:export[^\S\r\n]+)?AI_GATEWAY_VERSION[^\S\r\n]*[=:]",
    (root / env_example).read_text(encoding="utf-8-sig"),
    re.MULTILINE,
)
if len(assignments) != 1:
    raise SystemExit(f"{env_example} must set AI_GATEWAY_VERSION exactly once")
env_probe = compose_config(env_example, "-", """\
services:
  version-check:
    image: scratch
    environment:
      VERSION: ${AI_GATEWAY_VERSION-}
""")
checks[f"{env_example} version"] = env_probe["services"]["version-check"]["environment"]["VERSION"]

errors = [
    f"{name} is {actual!r}, expected {version!r}"
    for name, actual in checks.items()
    if actual != version
]
if errors:
    raise SystemExit("\n".join(errors))

changelog = (root / "CHANGELOG.md").read_text(encoding="utf-8")
if not re.search(
    rf"^## \[{re.escape(version)}\] - \d{{4}}-\d{{2}}-\d{{2}}$",
    changelog,
    re.MULTILINE,
):
    raise SystemExit(f"CHANGELOG.md has no dated [{version}] release heading")
PY

echo "release version verified: v${version}"
