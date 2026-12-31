# Reject invalid chat requests

A caller gets an error before the provider receives a request.

## Sub-features

- `bad-key` rejects an invalid bearer token.
- `bad-tier` rejects an unsupported tier for a valid key.

## How to get to it (user POV)

POST JSON to `/v1/chat/completions` for `parity-model` with an empty `messages` array.

## Driving it with verify

Preconditions: `"$v" gateway` passes the seeded catalog check.

- **Wrong key.** In the first POST from `"$v" gateway`, expect HTTP 401 and `mock_calls=0`.
- **Wrong tier.** The second POST uses the fixture key and `service_tier: ultrafast`. Expect HTTP 400, `unsupported_service_tier` and `mock_calls=0`.

## Gotchas

Check the next valid request reaches the mock. An unavailable provider is not proof of admission control.
