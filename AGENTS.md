# ai-gateway contributor guide

> Status: Current.

- **Verification:** Run `make check-fast` (and `make verify-console` for UI changes; `make verify-go` and `make verify-parity` for Gateway).
- **Delivery:** After local verification and explicit push authorization, push directly to `main` on GitHub (`origin`). No PR is required.
- **Safety:** `./scripts/run-real-upstream-smoke.sh` makes paid external calls; require explicit authorization first.
- **Invariants:** Validate per-model `service_tiers` after body allowlist and before logging/pricing; request logs are a projection, not the financial ledger; seed Select-backed React Hook Form fields in `defaultValues`.

## Gateway priorities

- P0: Verify identity, permissions and accounting admission before paid dispatch. Once admitted, preserve upstream protocol semantics and deliver the response. Usage collection, diagnostics, logs and statistics must not change a valid response.
- P1: Alert on metering, pricing and settlement errors. Never charge uncertain amounts. Commit facts, unique receipts, nonzero account updates and intent retirement atomically. Retry only frozen financial events with the original UUID, never the upstream call.
- P2: Request logs, diagnostics, statistics and rankings are best effort. Keep them out of financial transactions. Call success, observed usage, known price, confirmed settlement and log persistence are distinct outcomes.
