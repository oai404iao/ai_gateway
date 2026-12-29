#!/usr/bin/env bash
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$repo_root"

requested="${1:-}"
tag="${requested#refs/tags/}"
version="${tag#v}"
output_dir="${2:-target/release-package}"
binary="${RELEASE_BINARY:-bin/ai-gateway}"

if [[ -z "$version" ]]; then
    echo "usage: $0 <version-or-v-tag> [output-directory]" >&2
    exit 2
fi

"$repo_root/scripts/check-release-version.sh" "$version"
if [[ ! -x "$binary" ]]; then
    echo "missing release binary: $binary" >&2
    exit 1
fi

license_materials="${RELEASE_LICENSE_MATERIALS:-target/third-party-licenses}"
if [[ -z "${RELEASE_LICENSE_MATERIALS:-}" ]]; then
    python3 "$repo_root/scripts/generate-third-party-notices.py" \
        --binary "$binary" --output "$license_materials"
fi
if [[ ! -s "$license_materials/THIRD_PARTY_NOTICES.md" ]] \
    || [[ ! -d "$license_materials/LICENSES/go" ]] \
    || [[ ! -d "$license_materials/LICENSES/npm" ]] \
    || ! find "$license_materials/LICENSES/go" -type f -size +0c -print -quit | grep -q . \
    || ! find "$license_materials/LICENSES/npm" -type f -size +0c -print -quit | grep -q .; then
    echo "invalid release license materials: $license_materials" >&2
    exit 1
fi
if ! cmp -s LICENSES/shadcn-ui-MIT.txt "$license_materials/LICENSES/shadcn-ui-MIT.txt" \
    || ! grep -q 'shadcn/ui.*LICENSES/shadcn-ui-MIT\.txt' "$license_materials/THIRD_PARTY_NOTICES.md"; then
    echo "missing or invalid shadcn/ui license or index entry: $license_materials" >&2
    exit 1
fi

target="${RELEASE_TARGET:-$(go env GOOS)-$(go env GOARCH)}"
if [[ ! "$target" =~ ^[A-Za-z0-9._-]+$ ]]; then
    echo "invalid release target: $target" >&2
    exit 1
fi
archive_base="ai-gateway-v${version}-${target}"
stage="$(mktemp -d)"
trap 'rm -rf "$stage"' EXIT

package="$stage/$archive_base"
install -d "$package/bin"
install -m 0755 "$binary" "$package/ai-gateway"
ln -s ../ai-gateway "$package/bin/ai-gateway"
install -m 0644 "$license_materials/THIRD_PARTY_NOTICES.md" "$package/"
cp -a "$license_materials/LICENSES" "$package/"
for file in README.md README.zh-CN.md CHANGELOG.md LICENSE LICENSES/OFL-1.1.txt \
    assets/logo.svg web/console/NOTICES.md config.example.toml \
    docker-compose.yml docker-compose.transport.yaml \
    deploy/compose/{config.example.toml,env.example} deploy/postgres/init/001-observability.sql \
    deploy/systemd/{ai-gateway.service,config.example.toml} \
    docs/README.md docs/user/*.md docs/reference/*.md docs/reference/request-allowlists.json \
    docs/openapi/console-v1.yaml; do
    install -Dm0644 "$file" "$package/$file"
done

python3 - "$package" "$(git rev-parse HEAD)" <<'PY'
from pathlib import Path
import re
import sys

package = Path(sys.argv[1]).resolve()
revision = sys.argv[2]
for name in ("docker-compose.prd.yaml", "docker-compose.sqlite.yaml"):
    source = Path(name).read_text(encoding="utf-8")
    # Keep interpolation and relative mounts intact for the operator's host.
    runtime, count = re.subn(r"^    build:\n(?:      .*\n)+", "", source, flags=re.MULTILINE)
    if count != 1:
        raise SystemExit(f"{name}: expected one source build section")
    header = "# Linux archive: use a matching prebuilt Go image. See docs/user/README.md.\n"
    (package / name).write_text(header + runtime, encoding="utf-8")


def source_link(match):
    target, separator, fragment = match[1].partition("#")
    path = (page.parent / target).resolve()
    if path.exists():
        return match[0]
    relative = path.relative_to(package)
    kind = "tree" if relative.is_dir() else "blob"
    return f"](https://github.com/oai404iao/ai_gateway/{kind}/{revision}/{relative}{separator}{fragment})"


for page in [*package.glob("README*.md"), *(package / "docs").rglob("*.md")]:
    text = page.read_text(encoding="utf-8")
    page.write_text(re.sub(r"\]\(([^:)\s]+)\)", source_link, text), encoding="utf-8")
PY

mkdir -p "$output_dir"
archive="$output_dir/${archive_base}.tar.gz"
source_date_epoch="${SOURCE_DATE_EPOCH:-$(git log -1 --format=%ct)}"
tar \
    --sort=name \
    --mtime="@${source_date_epoch}" \
    --owner=0 \
    --group=0 \
    --numeric-owner \
    -C "$stage" \
    -czf "$archive" \
    "$archive_base"

(
    cd "$output_dir"
    sha256sum "$(basename "$archive")" > SHA256SUMS
)

printf '%s\n' "$archive" "$output_dir/SHA256SUMS"
