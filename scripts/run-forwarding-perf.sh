#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."

usage() {
    echo 'Usage: scripts/run-forwarding-perf.sh [--duration 1s] [--gateway-bin /absolute/path]'
    echo 'Runs 12 loopback cases. Duration per case: 1s by default, up to 30m.'
    echo 'Requires Go and a local Docker engine with postgres:18.4-alpine already present.'
}

duration=1s
binary=''
while (($#)); do
    case "$1" in
        --duration) duration="${2:?missing duration}"; shift 2 ;;
        --gateway-bin) binary="${2:?missing gateway binary}"; shift 2 ;;
        --help|-h) usage; exit 0 ;;
        *) usage >&2; exit 2 ;;
    esac
done
if [[ -z "$binary" ]]; then
    binary="$PWD/bin/perf-gateway"
    CGO_ENABLED=0 go build -trimpath -o "$binary" ./cmd/gateway
elif [[ "$binary" != /* || ! -f "$binary" || ! -x "$binary" ]]; then
    echo '--gateway-bin requires an absolute path to an executable file' >&2
    exit 2
fi
export GATEWAY_PARITY_BIN="$binary" GATEWAY_PERF_DURATION="$duration"
exec go test -count=1 -timeout=8h -v -run '^TestForwardingPerf$' ./e2e/go_parity
