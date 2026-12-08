#!/usr/bin/env bash
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
classifier="$repo_root/scripts/ci-changed-areas.sh"

docs_only=$'docs=true\nrust=false\nconsole=false\nimage=false'
docs_and_rust=$'docs=true\nrust=true\nconsole=false\nimage=false'
rust_only=$'docs=false\nrust=true\nconsole=false\nimage=false'
console_only=$'docs=false\nrust=false\nconsole=true\nimage=false'
rust_and_image=$'docs=false\nrust=true\nconsole=false\nimage=true'
system_e2e=$'docs=true\nrust=true\nconsole=true\nimage=false'
image_only=$'docs=false\nrust=false\nconsole=false\nimage=true'
all_areas=$'docs=true\nrust=true\nconsole=true\nimage=true'

assert_areas() {
    local name="$1"
    local expected="$2"
    local actual
    shift 2

    if (($# == 0)); then
        actual="$("$classifier" </dev/null)"
    else
        actual="$(printf '%s\n' "$@" | "$classifier")"
    fi

    if [[ "$actual" != "$expected" ]]; then
        printf 'case %q failed\nexpected:\n%s\nactual:\n%s\n' \
            "$name" "$expected" "$actual" >&2
        return 1
    fi
}

assert_areas \
    "agent documentation and gitignore" \
    "$docs_only" \
    ".agents/skills/example/SKILL.md" \
    "src/persistence/AGENTS.md" \
    "web/console/AGENTS.md" \
    "crates/AGENTS.md" \
    ".editorconfig" \
    "lefthook.yml" \
    ".gitignore"
assert_areas "Rust source" "$rust_only" "src/main.rs"
assert_areas "Connector SDK source" "$rust_only" "crates/connector-sdk/src/lib.rs"
assert_areas "Connector SDK manifest" "$rust_only" "crates/connector-sdk/Cargo.toml"
assert_areas "Connector ABI fixture" "$rust_only" "crates/connector-sdk/tests/fixture.c"
assert_areas "Rust manifests and lint configs" "$rust_only" "Cargo.lock" "rustfmt.toml" "deny.toml"
assert_areas "Rust toolchain pin" "$rust_and_image" "rust-toolchain.toml"
assert_areas "Console source" "$console_only" "web/console/src/main.tsx"
assert_areas "Console manifest" "$console_only" "web/console/package.json"
assert_areas "Docker image recipe" "$image_only" "Dockerfile"
assert_areas "OpenAPI contract" "$system_e2e" "docs/openapi/console-v1.yaml"
assert_areas "Embedded request policy" "$docs_and_rust" "docs/reference/request-allowlists.json"
assert_areas "Request policy documentation" "$docs_only" "docs/reference/request-allowlists.md"
assert_areas "workflow" "$system_e2e" ".github/workflows/ci.yml"
assert_areas "Docker build script" $'docs=true\nrust=true\nconsole=false\nimage=true' "scripts/generate-third-party-notices.py"
assert_areas "system E2E" "$system_e2e" "e2e/run.py"
assert_areas "shared upstream fixture" "$system_e2e" "mock/scenarios/responses.json"
assert_areas "system E2E docs" "$docs_only" "e2e/README.md" "mock/README.md"
assert_areas "unknown path" "$all_areas" "new-area/file.txt"
assert_areas "empty change set" "$all_areas"

echo "ci changed-area classification tests passed"
