# Chat and streaming Responses

The caller receives JSON or live events and pays for measured usage.

## Sub-features

- `chat-json` forwards only allowed fields to the configured model.
- `responses-sse` delivers the first event before the provider finishes.
- `charges` preserves the settled amounts across restart.

## How to get to it (user POV)

POST to `/v1/chat/completions` or `/v1/responses` with the fixture key and `parity-model`.

## Driving it with verify

Preconditions: `"$v" gateway` loads the parity route and a balance of 10.

- **Chat.** In `"$v" gateway`, the POST with `unrecognized: true` returns 200, `actual-chat` and `mock_calls=1`. The mock checks that it received `upstream-alias` without the extra field or forwarded client address.
- **Stream.** The POST with `stream: true` returns 200 and `mock_calls=2`. Check `SSE first` for `response.created`, then `response.completed` without private `attribution`.
- **Read back.** After restart, the joined rows show input, cached input, output and cost: chat `10|2|3|0.015`, Responses `4|0|1|0.006`. Balance and key quota used are `9.979|0.021`.

## Gotchas

The mock waits for the client to read the first event. A buffered terminal body alone fails. Check both settlement rows and account totals, not just HTTP success.
