#!/usr/bin/env bash
set +x
set -euo pipefail

usage() {
  printf 'Usage: %s --allow-paid [--all|--search-only|--images-edit-only]\n' "$0" >&2
  exit 2
}

[[ ${1:-} == --allow-paid && $# -le 2 ]] || usage
mode=--all
if (( $# == 2 )); then mode=$2; fi
case "$mode" in
  --all|--search-only|--images-edit-only) ;;
  *) usage ;;
esac
readonly mode
cd "$(dirname "${BASH_SOURCE[0]}")/.."
umask 077
work=$(mktemp -d)
readonly work
trap 'rm -rf -- "$work"' EXIT
CGO_ENABLED=0 go test -mod=readonly -tags paid_smoke -c -o "$work/smoke" ./e2e/go_parity

env_file=${REAL_UPSTREAM_ENV_FILE:-.env.real-upstream}
if [[ -f $env_file ]]; then
  # Only source a trusted, developer-owned shell assignment file.
  set -a
  # shellcheck disable=SC1090
  source "$env_file"
  set +a
elif [[ -n ${REAL_UPSTREAM_ENV_FILE:-} ]]; then
  printf 'Missing designated smoke configuration file.\n' >&2
  exit 2
fi

TMPDIR="$work" RUN_REAL_UPSTREAM_SMOKE=1 "$work/smoke" \
  -test.run '^TestPaidUpstream$' -test.v -test.count=1 -test.timeout=0 -paid-smoke="${mode#--}"
