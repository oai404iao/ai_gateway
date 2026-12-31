---
name: verify-gateway
description: Verify AI Gateway HTTP admission, forwarding, SSE and SQLite charges with a local Gateway process. Use the focused Go checks for retry eligibility, WebSocket interrupts and OAuth refresh.
---

# Verify AI Gateway

## Launch

Run from the repository root on Linux with Git, Python 3, the Go version in `go.mod` and cached Go modules. Read the [feature map](features/README.md) first.

```sh
.agents/skills/verify-gateway/verify gateway
```

One command builds `./cmd/gateway` without Console assets, launches it, checks readiness, drives both HTTP routes and tears down. `TestGatewaySQLiteParity` migrates an empty private SQLite database, stops the process, loads `e2e/go_parity/seed_sqlite.sql` with a loopback provider and restarts. Each run owns its ports and directory. Never supply an existing binary, configuration, database, provider or key.

## Doctor

The check runs before the first POST. In the printed `run.log`, check the build revision, working tree and `ai-gateway` version. After `/health` returns 204, `doctor GET` must show the test's loopback `/v1/models`, HTTP 200 and `parity-model` under the seeded key. Health alone does not prove the seed loaded. On failure inspect the first error, then rerun `verify gateway` for a fresh instance. Never probe a shared port.

## Drive

Use the launch command once for admission and forwarding. These separate commands exercise Go packages, not the Gateway executable:

```sh
.agents/skills/verify-gateway/verify retry
.agents/skills/verify-gateway/verify interrupt
.agents/skills/verify-gateway/verify refresh
```

Use `verify-ledger` for financial replay. A clean restart with unchanged charges does not prove replay safety.

## Evidence

Keep the printed `~/.local/state/agents/tmp/verify-<case>.<id>/run.log`. Report the case, revision, local changes, command, observed results, log path and any unverified entry points. Require exit zero and the final `PASS <case>`. The helper disables the Go test cache, requires named tests to pass and rejects skips. A package `ok` alone can mean zero tests ran.

For `gateway`, `TestGatewaySQLiteParity` checks the catalog and logs the HTTP exchanges and SQL results. Compare each request and response with the cumulative mock count, then check the post-restart SQL rows in the map. Do not substitute request logs for financial receipts or weaken a failing fixture.

## Cleanup

Parity stops its own processes and mock. The helper removes its temporary build, configuration and SQLite files on success or failure. After it exits, check that the printed log survives and no work directory remains beside it. Do not kill processes by name.

## Helpers

`verify` accepts only the four cases above. It uses a fresh home, no Go workspace or module downloads, and passes no inherited Gateway settings, proxy, database or paid smoke flags to tests. Missing offline dependencies block the run. Use `/maintain-verification-skill` to update the map when behavior changes.
