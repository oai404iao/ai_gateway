#!/usr/bin/env bash
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$repo_root"

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

python3 - <<'PY'
from pathlib import Path

import yaml

for relative in (
    ".github/workflows/ci.yml",
    ".github/workflows/security.yml",
):
    # BaseLoader preserves `on` as a string rather than a YAML 1.1 boolean.
    workflow = yaml.load(Path(relative).read_text(encoding="utf-8"), Loader=yaml.BaseLoader)
    actual = workflow["on"]["pull_request"]["types"]
    assert isinstance(actual, list) and set(actual) == {"opened", "synchronize", "reopened"}, (
        f"{relative}: unexpected pull_request types {actual}"
    )

print("workflow pull-request event contracts passed")
PY

mkdir -p "$tmp/bin"
cat > "$tmp/bin/gh" <<'SH'
#!/usr/bin/env bash
set -euo pipefail

if [[ "$1" == api && "$*" == *"/actions/workflows/ci.yml/runs?"* ]]; then
    case "${MOCK_CI_RESULT:-success}" in
        success)
            cat <<'JSON'
{"workflow_runs":[{"id":123,"path":".github/workflows/ci.yml","head_sha":"1111111111111111111111111111111111111111","head_branch":"main","event":"push","status":"completed","conclusion":"success"}]}
JSON
            ;;
        failed)
            cat <<'JSON'
{"workflow_runs":[{"id":123,"path":".github/workflows/ci.yml","head_sha":"1111111111111111111111111111111111111111","head_branch":"main","event":"push","status":"completed","conclusion":"failure"}]}
JSON
            ;;
        wrong-sha)
            cat <<'JSON'
{"workflow_runs":[{"id":123,"path":".github/workflows/ci.yml","head_sha":"2222222222222222222222222222222222222222","head_branch":"main","event":"push","status":"completed","conclusion":"success"}]}
JSON
            ;;
    esac
elif [[ "$1" == api && "$*" == *"/actions/runs/123/jobs?"* ]]; then
    if [[ "${MOCK_GATE_RESULT:-success}" == success ]]; then
        printf '%s\n' '{"jobs":[{"name":"ci-gate","status":"completed","conclusion":"success"}]}'
    else
        printf '%s\n' '{"jobs":[{"name":"ci-gate","status":"completed","conclusion":"failure"}]}'
    fi
else
    echo "unexpected gh invocation: $*" >&2
    exit 1
fi
SH
chmod +x "$tmp/bin/gh"

GH_BIN="$tmp/bin/gh" \
    GH_REPO=oai404iao/ai_gateway \
    scripts/require-successful-main-ci.sh \
    1111111111111111111111111111111111111111

if MOCK_CI_RESULT=failed \
    GH_BIN="$tmp/bin/gh" \
    GH_REPO=oai404iao/ai_gateway \
    scripts/require-successful-main-ci.sh \
    1111111111111111111111111111111111111111 \
    >/dev/null 2>&1
then
    echo "failed CI unexpectedly satisfied the release gate" >&2
    exit 1
fi

if MOCK_CI_RESULT=wrong-sha \
    GH_BIN="$tmp/bin/gh" \
    GH_REPO=oai404iao/ai_gateway \
    scripts/require-successful-main-ci.sh \
    1111111111111111111111111111111111111111 \
    >/dev/null 2>&1
then
    echo "a different commit unexpectedly satisfied the release gate" >&2
    exit 1
fi

if MOCK_GATE_RESULT=failed \
    GH_BIN="$tmp/bin/gh" \
    GH_REPO=oai404iao/ai_gateway \
    scripts/require-successful-main-ci.sh \
    1111111111111111111111111111111111111111 \
    >/dev/null 2>&1
then
    echo "failed ci-gate unexpectedly satisfied the release gate" >&2
    exit 1
fi

version="$(scripts/gateway-version.sh)"
python3 - "$tmp/version" "$version" <<'PY'
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys

root = Path(sys.argv[1])
version = sys.argv[2]
checker = "scripts/check-release-version.sh"
compose = "docker-compose.prd.yaml"
sqlite = "docker-compose.sqlite.yaml"
example = "deploy/compose/env.example"
for relative in (checker, compose, sqlite, example, "scripts/gateway-version.sh", "cmd/gateway/main.go", "CHANGELOG.md",
                 "web/console/package.json"):
    target = root / relative
    target.parent.mkdir(parents=True, exist_ok=True)
    shutil.copyfile(relative, target)


def verify():
    return subprocess.run(
        ["bash", str(root / checker), version], capture_output=True, text=True,
        env={**os.environ, "AI_GATEWAY_VERSION": mismatch},
    )


mismatch = "0.0.1" if version != "0.0.1" else "0.0.2"
(root / ".env").write_text(f"AI_GATEWAY_VERSION={mismatch}\n", encoding="utf-8")
positive = verify()
assert positive.returncode == 0, positive.stderr
def compose_fixture(image_version, build_version):
    return json.dumps({"services": {"gateway": {
        "image": f"fixture:${{AI_GATEWAY_VERSION:-{image_version}}}",
        "build": {"context": ".", "args": {"VERSION": f"${{AI_GATEWAY_VERSION:-{build_version}}}"}},
    }}})


example_text = Path(example).read_text(encoding="utf-8")
for relative, modified, diagnostic in (
    ("cmd/gateway/main.go", f'const version = "{mismatch}"\n', "cmd/gateway/main.go version"),
    (compose, compose_fixture(mismatch, version), "gateway image tag"),
    (compose, compose_fixture(version, mismatch), "gateway build VERSION"),
    (sqlite, compose_fixture(mismatch, version), "docker-compose.sqlite.yaml gateway image tag"),
    (example, example_text + f"\nexport AI_GATEWAY_VERSION = {version}\n", "exactly once"),
    (example, example_text + f"\nAI_GATEWAY_VERSION={mismatch}\n", "exactly once"),
    (example, f"\ufeffAI_GATEWAY_VERSION={mismatch}\n{example_text}", "exactly once"),
    (example, example_text + f"\n\u00a0AI_GATEWAY_VERSION={mismatch}\n", "exactly once"),
    (example, f"AI_GATEWAY_VERSION='{mismatch}'\n", f"version is '{mismatch}'"),
    (example, f'AI_GATEWAY_VERSION={mismatch}\nZZZ_NOTE="line\\nAI_GATEWAY_VERSION={version}\\nend"\n',
     f"version is '{mismatch}'"),
):
    target = root / relative
    target.write_text(modified, encoding="utf-8")
    result = verify()
    assert result.returncode != 0 and diagnostic in result.stderr, (diagnostic, result)
    shutil.copyfile(relative, target)
PY

mkdir -p "$tmp/package/licenses/LICENSES/"{go,npm} "$tmp/package/output"
printf '#!/usr/bin/env sh\n' > "$tmp/package/ai-gateway"
chmod +x "$tmp/package/ai-gateway"
printf '%s\n' 'shadcn/ui [MIT](LICENSES/shadcn-ui-MIT.txt)' > "$tmp/package/licenses/THIRD_PARTY_NOTICES.md"
printf '%s\n' license > "$tmp/package/licenses/LICENSES/go/LICENSE"
printf '%s\n' license > "$tmp/package/licenses/LICENSES/npm/LICENSE"
package_fixture() {
    RELEASE_BINARY="$tmp/package/ai-gateway" \
    RELEASE_LICENSE_MATERIALS="$tmp/package/licenses" \
    RELEASE_TARGET=linux-amd64 \
        scripts/package-release.sh "$version" "$tmp/package/output" >/dev/null
}
if package_fixture 2>"$tmp/package/error"; then
    echo "release accepted missing shadcn/ui license" >&2
    exit 1
fi
grep -q 'shadcn/ui' "$tmp/package/error"
cp LICENSES/shadcn-ui-MIT.txt "$tmp/package/licenses/LICENSES/"
package_fixture
base="ai-gateway-v${version}-linux-amd64"
(cd "$tmp/package/output" && sha256sum -c SHA256SUMS && tar -xzf "$base.tar.gz")
package="$tmp/package/output/$base"
for file in assets/logo.svg web/console/NOTICES.md LICENSES/OFL-1.1.txt LICENSES/shadcn-ui-MIT.txt \
    deploy/postgres/init/001-observability.sql deploy/compose/{config.example.toml,env.example} \
    deploy/systemd/{ai-gateway.service,config.example.toml} config.example.toml \
    docker-compose.yml docker-compose.transport.yaml; do
    cmp "$file" "$package/$file"
done
for file in THIRD_PARTY_NOTICES.md LICENSES/{go,npm}/LICENSE; do
    cmp "$tmp/package/licenses/$file" "$package/$file"
done
(
    cd "$package"
    test -x ai-gateway
    test -x bin/ai-gateway
    for file in README.md README.zh-CN.md docs/user/{quickstart,production-deployment,sqlite}.md; do
        test -s "$file"
    done
    python3 - "$version" <<'PY'
import json
import os
from pathlib import Path
import subprocess
import sys


def services(backend, env_file):
    config = subprocess.check_output(
        ["docker", "compose", "--env-file", env_file, "-f", f"docker-compose.{backend}.yaml",
         "config", "--format", "json"], env={k: os.environ[k] for k in ("PATH", "HOME")},
    )
    return json.loads(config)["services"]


prd = services("prd", "deploy/compose/env.example")
sqlite = services("sqlite", "/dev/null")
for backend, gateway in (("prd", prd["gateway"]), ("sqlite", sqlite["gateway"])):
    assert "build" not in gateway, backend
    assert gateway["image"] == f"ghcr.io/oai404iao/ai_gateway:{sys.argv[1]}", gateway["image"]
init = next(v for v in prd["postgres"]["volumes"] if v["target"] == "/docker-entrypoint-initdb.d")
assert init["read_only"] and Path(init["source"]) == Path.cwd() / "deploy/postgres/init", init
PY
)
echo "release automation tests passed"
python3 scripts/test-third-party-notices.py
