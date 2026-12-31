# AI Gateway verification map

Run `v=.agents/skills/verify-gateway/verify` at the repository root. Each invocation starts fresh. Use one `"$v" gateway` log for both HTTP features. The other cases use synthetic credentials and local Go fixtures. They do not cover deployment, PostgreSQL, the browser or a real provider.

| Case | User path | Evidence |
| --- | --- | --- |
| `gateway` | [Reject invalid chat requests](admission.md) | HTTP errors and zero provider calls |
| `gateway` | [Chat and streaming Responses](forwarding.md) | Wire data, provider count and settled SQLite rows |
| `retry` | [Retry eligibility](retry.md) | Relay tests and provider call counts |
| `interrupt` | [Interrupt and continue a response](interrupt.md) | Socket events and relay receipts |
| `refresh` | [Refresh a Codex credential](refresh.md) | Handler responses and persisted generation |

Match each claim to its entry point and named test in `run.log`. For package tests, a pass records that the test checked the stated outcome, not a raw wire capture. Report missing prerequisites, skipped cases and failed commands explicitly.
