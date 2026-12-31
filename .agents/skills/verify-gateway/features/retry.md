# Retry eligibility

An eligible request can switch routes without repeating an uncertain dispatch.

## Sub-features

- `fallback` selects an eligible backup within budget.
- `no-replay` preserves a committed stream or uncertain send.

## How to get to it (user POV)

POST to `/v1/responses` or send `response.create` over WebSocket with a backup route available.

## Driving it with verify

Preconditions: `"$v" retry` uses the relay's local providers and disposable SQLite fixtures.

- **Switch routes.** In `"$v" retry`, `TestRetryBoundaries/status` checks one fallback after HTTP 503. `disabled` preserves the rejection. Check `TestRetryDispatchBudget` for budget and binding rules.
- **Disable retries.** `TestRetryDispatchMatrix` distinguishes a preparation failure, which can switch routes without spending budget, from a dispatch marked not sent, which cannot retry with retries disabled.
- **Avoid replay.** `http-written` and `ws-written` must not call the backup. `TestFirstSSEErrorDoesNotReplay` checks one dispatch, HTTP 200 with the original error event and one zero-cost receipt.

## Gotchas

An error inside SSE is not an HTTP rejection. Check the named subtests, not just the parent result.
