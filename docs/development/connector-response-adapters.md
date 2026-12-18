# Connector response adapters

> Status: current.

Response adapters let an explicitly enabled protocol-4 plugin normalize HTTP
JSON or SSE text without changing the client format, original usage or terminal
result. Select `passthrough` explicitly to disable adaptation. The host owns
framing, transport, failure handling and financial decisions.

## On this page

- [Build the local fixture](#runnable-fixture-and-verification)
- [Choose supported modes](#scope-and-versioning)
- [Follow JSON and SSE execution](#host-responsibilities-and-ordering)
- [Handle protected fields and failures](#metering-terminal-and-failure-boundaries)

## Scope and versioning

Command protocol 4 requires `attempt.describe/v2` for each operation. The
`protocols` entries select adaptation modes. The separate `observation` plan
selects the observer for original upstream bytes. Codex uses `passthrough`
for every operation and a native observer for Responses HTTP and WebSocket.
See the [SDK command reference](../../crates/connector-sdk/docs/commands.md).

Only HTTP Chat Completions and HTTP Responses can opt into `json` or `sse`
adaptation. This is same-format response normalization, not a cross-protocol
bridge. WebSocket, standalone search and Images may declare `passthrough` only.
No implicit protocol grants, client `ApiFormat` changes, or JSON/SSE framing
changes are permitted.

| Mode | Buffering and execution | Available operations |
|---|---|---|
| `passthrough` | Existing streaming path; no new response buffering | All supported operations |
| `json` | At most 8 MiB before downstream dispatch | HTTP Chat Completions / Responses |
| `sse` | One bounded logical data payload per synchronous call | HTTP Chat Completions / Responses |

## Host responsibilities and ordering

Each upstream attempt pins its plugin generation, including its library,
settings, descriptor and all response calls. Descriptors can be
cached per operation/generation. The compiled runtime intersects persisted
transport permissions with supported plugin protocols; persistent permissions
are not automatically extended.

Request policy, model selection, transforms, plugin request preparation,
outbound guards and authentication keep their existing order. The host owns
the selected route, final status and headers, transport dispatch, framing,
admission, billing and durable logging. A response command cannot authorize
retries after dispatch or perform plugin-owned HTTP requests.

After receiving upstream headers, explicit `json` mode buffers at most 8 MiB
and validates adapted JSON before downstream dispatch. An oversized or invalid
body fails closed. Observation does not need this buffer.

Explicit `sse` mode parses bounded SSE frames incrementally, dispatches one
data payload at a time, and encodes the returned events using host framing.
The existing 8 MiB frame ceiling also bounds envelope bytes.
It never interprets arbitrary TCP/HTTP chunks as logical events. Input event
data is bounded to 1 MiB, state to a 64 KiB JSON object, each result to 16 events,
and serialized output metadata to the ABI's 1 MiB ceiling. Comment-only and
data-less frames are not arbitrary adaptation callbacks.

State starts at `{}` and is owned only by the current request. The host passes
the returned state to the next synchronous call; plugins must not retain
payloads or create mutable request globals. Finish uses an empty data body,
runs before yielding the actual terminal and must return no events; it cannot
synthesize or repeat successful completion. EOF without a terminal may call
finish before failing. Missing Chat `[DONE]` or a missing Responses terminal
causes stream failure rather than EOF success.

## Metering, terminal and failure boundaries

The host independently inspects original and adapted protected semantics.
Recursive `usage`, `service_tier`, `id`, `model`, `type`, `status`, `error`, `finish_reason`,
`index`, `call_id`, `name`, `namespace`, and `role` fields must be preserved;
response text adaptation cannot turn a failure into success,
remove/add/change known usage, or manufacture completion. Upstream usage is
the sole financial source. Response-adapter output is never authoritative
metering. The [response observer](usage-normalization.md) reads the original
upstream input before adaptation and event patches. The observer never
receives adapter state or writes output bytes.
The complete accepted protected projection and tests live in host code, not in
the SDK's generic size validators.

Inputs with usage, terminal, sequence-number or tool-call semantics produce
exactly one corresponding output event. Only content-only events without these
constraints can fan out within the bounded output contract. A descriptor cannot
select JSON adaptation while declaring `successful_response_is_sse:true`.

Malformed JSON, invalid metadata/state, exceeded limits, plugin errors and
protected-semantic mismatches fail closed. JSON adaptation errors produce
sanitized HTTP failures. Streaming errors abort the response body; if headers
have not flushed, the client may observe a closed connection instead of an
HTTP status. There is no retry, candidate switching or fabricated successful
terminal. Incomplete streams are not repaired by `finish`.

Synchronous native plugins must be pure and promptly bounded, but these are
contract requirements rather than sandbox guarantees. The
[native plugin trust boundary](connector-plugins.md) still applies: reviewed
administrator-installed code executes with host privileges.

## Runnable fixture and verification

Build the example from the repository root:

```sh
cargo build --locked -p ai-gateway-connector-sdk --example response_adapter
cargo test --locked -p ai-gateway-connector-sdk --all-targets
```

The artifact is `target/debug/examples/libresponse_adapter.so` on Linux, ID
`example-response-adapter`, protocol 4. Settings schema 1 contains `label`,
`mode` and `supported_protocols`; defaults are documented in the
[SDK README](../../crates/connector-sdk/README.md).

Normal JSON mode prefixes message/output text with `label`. Normal SSE mode
prefixes each text-containing event with `label + text_events + ":"`, starting
the request-local `text_events` counter at 1. It keeps numeric state only and
modifies text deltas, passing
usage, terminal events and `[DONE]` unchanged. Finish emits no events. The
`invalid` and `metering_tamper` modes intentionally violate the contract for
host failure tests; they are not production host settings or supported
adaptation behavior.

SDK tests cover type round trips, descriptor protocol/mode validation,
state/event/count/aggregate limits, fixture settings, content-only adaptation,
terminal preservation and independent request state. Host tests also cover
transport intersection, zero overlap, protected semantics and error-then-EOF
stream lifecycle.

The [system E2E suite](system-e2e.md) exercises JSON/SSE adaptation through the example plugin, including generation pinning, request-local state and durable settlement. [Real-upstream smoke](real-upstream-smoke.md) verifies the configured passthrough path, not a production response-adapter plugin. Neither suite establishes adapter-inclusive backup recovery.

## Related documents

- [Connector architecture](connector-plugins.md)
- [System E2E](system-e2e.md)
- [Real-upstream verification](real-upstream-smoke.md)
