#!/usr/bin/env bash
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$repo_root"

requested="${1:-}"
version="${requested#v}"
if [[ -z "$version" ]]; then
    echo "usage: $0 <version-or-v-tag>" >&2
    exit 2
fi
"$repo_root/scripts/check-release-version.sh" "$version"

test -z "$(gofmt -l cmd internal migrations web/console/*.go docs/reference/*.go)"
go mod verify
go vet -mod=readonly ./...
go test -mod=readonly -race ./...

pnpm --dir web/console install --frozen-lockfile
pnpm --dir web/console generate:api:check
pnpm --dir web/console format:check
pnpm --dir web/console typecheck
pnpm --dir web/console lint
pnpm --dir web/console test --maxWorkers=2
pnpm --dir web/console build

CGO_ENABLED=0 go test -mod=readonly -tags console ./...
CGO_ENABLED=0 go build -mod=readonly -trimpath -tags console -o bin/ai-gateway ./cmd/gateway
bin/ai-gateway --version | grep -Fx "ai-gateway ${version}"
python3 scripts/generate-third-party-notices.py --binary bin/ai-gateway

docker compose -f docker-compose.prd.yaml config --quiet
image="ai-gateway:release-check-${version}"
docker build \
    --build-arg "VERSION=${version}" \
    --build-arg "REVISION=$(git rev-parse HEAD)" \
    --build-arg "SOURCE_URL=$(git config --get remote.origin.url)" \
    --tag "$image" \
    .
docker run --rm "$image" --version | grep -Fx "ai-gateway ${version}"
docker image inspect \
    --format '{{ index .Config.Labels "org.opencontainers.image.licenses" }}' \
    "$image" \
    | grep -Fx "AGPL-3.0-only"
docker run --rm --entrypoint /bin/sh "$image" -ec '
    test -s /usr/share/doc/ai-gateway/LICENSE
    test -s /usr/share/doc/ai-gateway/THIRD_PARTY_NOTICES.md
    set -- /usr/share/doc/ai-gateway/LICENSES/go/github.com_google_uuid_*/LICENSE
    test -s "$1"
    set -- /usr/share/doc/ai-gateway/LICENSES/npm/fontsource-variable_geist_*/LICENSE
    test -s "$1"
'

echo "release verification passed: v${version}"
