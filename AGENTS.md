# ai-gateway contributor guide

> Status: Current.

- **Verification:** Run `make check-fast` (and `make verify-console` for UI changes; `make verify-go` and `make verify-parity` for Gateway).
- **Safety:** `./scripts/run-real-upstream-smoke.sh` makes paid external calls; require explicit authorization first.
- **Invariants:** Validate per-model `service_tiers` after body allowlist and before logging/pricing; request logs are a projection, not the financial ledger; seed Select-backed React Hook Form fields in `defaultValues`.
