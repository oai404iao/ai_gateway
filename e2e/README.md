# Run the Go gateway system tests

> Status: Current. The runner owns an isolated database and loopback upstreams.

## Prepare

Use Linux, Go, Python 3.11 or later, `uv`, Git and OpenSSL. Run these commands
from the repository root. The default suite needs no Rust toolchain, provider
account, browser or CLI client.

```bash
CGO_ENABLED=0 go build -o bin/ai-gateway ./cmd/gateway
uv run --no-project --with-requirements e2e/requirements.txt python -m unittest discover -s e2e
uv run --no-project --with-requirements e2e/requirements.txt python e2e/run.py --backend sqlite
```

For PostgreSQL, use a local Docker socket. Preload the pinned image before
running the suite. The runner refuses to pull images.

```bash
docker pull postgres:18.4-alpine@sha256:9a8afca54e7861fd90fab5fdf4c42477a6b1cb7d293595148e674e0a3181de15
uv run --no-project --with-requirements e2e/requirements.txt python e2e/run.py --backend postgres
```

## Choose optional checks

- `--binary PATH` selects an existing Go executable instead of `bin/ai-gateway`.
- `--browser` uses Chromium to sign in, rotate the session, edit credentials and
  routing, and read back charges. Install Console dependencies with
  `pnpm --dir web/console install --frozen-lockfile`, install Chromium with
  `pnpm --dir web/console exec playwright install chromium`, then run `make build`.
  Run `node --test e2e/browser-checks.test.mjs` for the offline browser assertions.
- `--transport-socket /absolute/path/to/transport.sock` sends General provider
  traffic through a running `gateway-transport` Unix socket. Start and stop the
  Rust process separately. Without this flag the suite uses Go transport.
- `--clients` replaces the synthetic Python tool cycle with the pinned Codex
  and Pi clients in [clients.json](clients.json). Use `--codex PATH` and
  `--pi PATH` to select local executables. Client homes and work directories
  contain only synthetic configuration and a random marker.

## Read results

Each run creates `target/system-e2e/<run-id>/report.json`. `--output` selects a
new subdirectory of `target/system-e2e`. Check `status`, `cleanup`, `client_mode`
and the scenario names before reporting coverage. The runner does not read the
Gateway deployment configuration, personal client state or provider credentials.

The default run uses the real Console API to bootstrap an administrator, provision
routes, test group grants, rotate the upstream secret and change the wire model.
It verifies Responses JSON, SSE and WebSocket continuation, raw response bytes,
usage, exact charges, balances and key quota. It blocks intent writes to verify
that admission fails without dispatch, then restores writes and checks recovery
in the same process. A separate scenario kills the process before an upstream
terminal. PostgreSQL restores a dump. SQLite tests exclusive ownership, backup, corruption
rejection and restoration with unresolved usage.

The suite checks both built-in providers, edits Codex settings with password
reauthorization, rejects stale writes, plans OAuth and rejects an invalid callback
state before token exchange. `--browser` also edits Codex settings. Forwarding
uses General. Only the offline tests use the Anthropic and custom counter fixtures.
