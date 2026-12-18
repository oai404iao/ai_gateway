# Gateway connector commands

> Status: Current command protocol 4, native ABI v1.

Use this reference when implementing a native connector. The [SDK guide](../README.md)
explains how to build and install a library; this page defines the commands the
gateway adapters expect. Passing ABI validation alone does not make a connector
routable.

Start with the operation and common request commands, then add only the optional
features your connector needs:

| Task | Contract |
| --- | --- |
| Declare operations and required commands | [Names and common rules](#names-and-common-rules) |
| Choose metadata compatibility | [Protocol versions](#protocol-versions) |
| Add administrator-configured settings | [Declarative settings](#declarative-settings) |
| Advertise transport and adaptation support | [`attempt.describe/v2`](#attemptdescribev2-protocol-4) |
| Prepare outbound request bytes, target and headers | [`attempt.body`](#attemptbody), [`attempt.target`](#attempttarget), [`attempt.headers`](#attemptheaders) |
| Plan replayable multipart edits | [Images edit planning](#images-edit-planning) |
| Adapt same-format JSON or SSE content | [Response adaptation](#bounded-response-adaptation-protocol-4) |
| Observe original responses and normalize counters | [Response observation](#response-observation), [Usage normalization](#usage-normalization) |
| Declare host-managed OAuth support | [Host-managed OAuth](#host-managed-oauth) |
| Implement the provider-specific Codex lifecycle | [Codex control adapter](#codex-control-adapter) |

## Protocol versions

The native C ABI, manifest command protocol, and individual command suffixes are
separate compatibility layers:

| Layer | Version and behavior |
| --- | --- |
| Native ABI | `v1`: exported descriptor, buffers, dispatch and release functions |
| Manifest protocol 4 | Required observation plan per operation and independent adaptation modes per transport |
| Observer ABI | `v1`: separate session table for native observers |
| Versioned commands | Suffixes such as `/v1` define that command's schema, not the native ABI |

Every manifest must explicitly declare `protocol_version: 4`. Missing and unsupported versions fail before dispatch.

## Names and common rules

Manifest `operations` uses these exact identifiers:

| Operation | Protocol values |
| --- | --- |
| `chat_completion` | `non_stream`, `sse` |
| `responses` | `non_stream`, `sse` |
| `responses-ws` | `websocket` |
| `web_search` | `non_stream` |
| `images_generation` | `non_stream` |
| `images_edit` | `non_stream` |

`websocket` is a protocol, not an alias for operation `responses-ws`.
Declare only implemented operations. An installed manifest alone does not
create an access, capability, route, or authorization grant.

Every routable external connector declares and implements:

```text
attempt.describe/v2
attempt.body
attempt.target
attempt.headers
```

`response.json/v1` and `response.event/v1` are required only when explicitly
selected by the descriptor's response modes. Native observation requires a
separate exported symbol, not a command in `manifest.commands`.

Images edit has the additional contract below. Calls are synchronous and may
occur concurrently; do not rely on a particular previous call, mutable
per-request global state, or retaining input pointers. Network dispatch,
timeouts, streaming, credentials, admission, billing, and durable state remain
host-owned.

All input/output metadata is a JSON object. Unless stated otherwise, input
and output raw bodies are empty. Do not wrap common command outputs in
`{"result":...}`: that envelope belongs only to the Codex control adapter.
Unknown metadata fields may contain host extensions; do not echo secrets back
unnecessarily.

## Declarative settings

A configurable plugin declares all three commands `settings.describe/v1`,
`settings.validate/v1`, and `settings.compile/v1`. A plugin without settings
declares none. Partial declarations are invalid; `settings.migrate/v1` is
optional only for a configurable plugin.

`settings.describe/v1` receives `{}` and returns a descriptor directly:

```json
{
  "schema_version": 1,
  "title": {"en": "Example settings"},
  "fields": [
    {
      "key": "mode",
      "label": {"en": "Mode"},
      "required": true,
      "type": "enum",
      "options": [{"value": "safe", "label": {"en": "Safe"}}]
    }
  ],
  "defaults": {"mode": "safe"}
}
```

Field types are `string` (required `max_length`), `boolean`, `integer`
(required `minimum` and `maximum`), and `enum` (required `options`).
Each option has a string `value` and localized `label`. Fields may include a
localized `description`. Localization is a bounded language-tag-to-plain-text
map, not HTML. Unknown attributes and values are rejected. Nested values,
secrets, executable expressions, and plugin JavaScript are not supported.

The SDK bounds descriptions/documents to 64 KiB, 64 fields, 4096 characters per
text, eight locales, and JavaScript-safe integer ranges. Defaults must satisfy
the descriptor. The host materializes defaults when explicitly initializing
settings; changing plugin defaults must not silently change existing settings.

`settings.validate/v1` receives `{"schema_version":1,"values":{"mode":"safe"}}`
and returns `{"valid":true,"errors":[]}` or a nonempty error list with
`{"field":"mode","code":"invalid_value"}` entries. Fields must exist in the
descriptor; codes use bounded lowercase ASCII letters, digits, and underscores.
Validation is deterministic and does not mutate input or perform I/O.

`settings.compile/v1` receives the same document after successful validation
and returns `{"config":{...}}`. The config is opaque to the host and consumed
only by the plugin. Every non-settings command on the configured instance
receives this immutable object in reserved metadata member `settings`.
Callers cannot supply or override that member. Input/output bodies of settings
commands are empty.

`settings.migrate/v1` receives
`{"from_schema_version":0,"values":{...}}` and returns
`{"schema_version":1,"values":{...}}`. The host revalidates the result before
saving. Migration must reject unsupported upgrades/downgrades rather than
silently discarding unknown data. It does not update database state itself.

An invocation instance binds a library artifact digest and settings revision.
Each logical request or maintenance operation pins one instance throughout its
execution. New publications cannot change an in-flight instance, and native
libraries remain resident for the process lifetime even after deactivation.

## `attempt.describe/v2` (protocol 4)

Input is `{"operation":"chat_completion"}` with an empty raw body. Return an
`AttemptDescriptor` directly and an empty raw body:

```json
{
  "capabilities": {
    "preserves_affinity_on_failure": false,
    "successful_response_is_sse": false,
    "changes_request_body": false,
    "allows_automatic_retry": false
  },
  "protocols": [
    {"protocol":"non_stream","response":"json"},
    {"protocol":"sse","response":"sse"}
  ],
  "observation": {"parser":"general","format":"open_ai_chat_completions"},
  "auth_mode": "channel_standard",
  "context_headers": []
}
```

`preserves_affinity_on_failure`, `successful_response_is_sse`, and
`changes_request_body` are required booleans. `successful_response_is_sse` means a successful
response is intrinsically SSE even when its upstream Content-Type is missing
or misleading; it is **not** merely a declaration that the operation supports
client-selected SSE. Ordinary Responses pass-through plugins should return
`false`.

The host uses these flags for every plugin. For HTTP, `changes_request_body`
signals that body-dependent request headers may be stale. A failed attempt
with a cache hit and `preserves_affinity_on_failure: true` keeps the binding
and suppresses automatic HTTP failover.

The descriptor also accepts three optional fields:

| Field | Default | Meaning |
| --- | --- | --- |
| `auth_mode` | `"channel_standard"` | Use the channel's standard authentication or declare `"host_oauth"` to require the [host-managed OAuth commands](#host-managed-oauth). |
| `websocket_limit_header` | absent | For `responses-ws` only. Optional lowercase upstream handshake header containing the maximum request size in bytes. The host enforces the limit. |
| `context_headers` | `[]` | List of incoming header names eligible for inclusion in the `attempt.context` input. |
| `capabilities.allows_automatic_retry` | `false` | Opt into HTTP retry subject to the operation, host retry policy and budget, and the affinity rule above. |

The Rust SDK emits these fields even at their defaults. The
[observation plan](#response-observation) is mandatory. The host rejects
unknown descriptor fields and does not infer an observer from `protocols`.

Preflight checks the `host_oauth` command declarations. The host selects
credentials and applies retry policy. The descriptor controls the projection
of incoming headers into `attempt.context`.

Protocol entries are unique and nonempty and must match
the operation's protocol values above. `response` is `passthrough`, `json`, or
`sse`. `json` requires `non_stream`, and `sse` requires `sse`; only
`chat_completion` and `responses` may opt into adaptation. WebSocket, standalone
search, and Images support `passthrough` only. Omission is not an implicit
transport grant. The host intersects these declarations with configured
capabilities before routing; it does not add a database transport or rewrite
the client's API format. `successful_response_is_sse:true` cannot be combined
with a `json` response entry.
The selected protocol's `response` mode controls response adaptation for every
plugin.

Descriptors are deterministic for the pinned configured generation, including
its settings; the host may cache them. New settings do not modify in-flight
requests. Invalid descriptors fail closed, without transport dispatch.

## `attempt.body`

Input metadata:

```json
{"operation":"responses","protocol":"sse"}
```

The raw input body is the host-prepared JSON request after client policy,
model selection, and transforms. Return the adapted raw JSON bytes and an
object metadata value (normally `{}`). A pass-through plugin returns the
original bytes without reserialization.

The host rejects non-object JSON, changes to the selected top-level `model`,
and any addition/removal/change of top-level `service_tier` (including adding
`null` where the field was absent or altering a value accepted by `service_tier` validation).
The same protected-field checks apply to the Codex `attempt` output.
These checks keep routing, `service_tier` validation,
and billing bound to host decisions. Multipart Images edit uses the separate
planning commands instead of sending image files to this command.

## `attempt.target`

Generic input metadata:

```json
{
  "operation":"responses",
  "base_url":"https://upstream.example/base",
  "path":"/v1/responses",
  "query":"trace=1"
}
```

`query` is a string without the leading `?`, or JSON `null`. `path` is supplied
for generic connectors; the Codex adapter omits it and derives the endpoint
from `operation`. Return:

```json
{"url":"https://upstream.example/base/v1/responses?trace=1"}
```

The host requires the configured base origin and user-info, forbids fragments,
and confines the result to the base path or one of its descendants. It rejects
cross-origin URLs and path escapes. Do not use URL-join behavior that silently
drops a configured path prefix. For WebSocket, follow the host's HTTP(S)
upstream target convention; the gateway owns dialing and protocol conversion.

## `attempt.headers`

Generic input metadata:

```json
{
  "operation":"responses",
  "protocol":"sse",
  "headers":{"content-type":"application/json","accept":"text/event-stream"}
}
```

Headers are represented as a string-to-string object, not a repeated-header
list. For Codex Responses over HTTP or WebSocket, the host also supplies
`model` and `service_tier` from the validated outbound JSON body. An absent
body tier is represented as `null`.

Return both `set` and `remove`, even when empty:

```json
{"set":{"x-provider-feature":"enabled"},"remove":["x-unused"]}
```

The host validates header names/values, rejects forbidden generated headers
(including transport/hop-by-hop, blocked forwarding metadata, cookies, and
WebSocket handshake headers), and applies the plan atomically. Generic
connector credential injection runs **after** this plan; do not manufacture
gateway-managed bearer/custom-header secrets. Plugin-provided `Authorization`
is removed before the selected host authentication is applied: no-auth leaves
it absent, and custom-header authentication sets only its configured header.
Shared outbound policy remains
in force immediately before transport dispatch.

Before preparing an attempt, the host invokes `attempt.context` if the plugin
manifest declares it. The input contains `operation`, nullable `credential_id`,
`request_id`, nullable `affinity_hash` (32 integer bytes), and a `headers` object.
The same `request_id` is used across candidates for an HTTP request or one
WebSocket `response.create`. The host matches `context_headers` case-insensitively
against its client header policy and excludes protected and Connection-nominated
headers. An empty list produces an empty object.

The host passes the opaque result as `request_context` on body and header calls.

Both Codex body and header calls receive `operation`, `protocol`, and
`request_context`. Only the header call receives the current `headers` and the
selected credential's `access_token`, nullable `account_id`, and `is_fedramp`.
The host verifies the resulting credential headers before dispatch. Configured
provider identity and privacy normalization belong to the plugin; the host does
not interpret provider settings or map them into a host privacy schema.

## Images edit planning

Plugins advertising `images_edit` must implement
`attempt.image_edit_plan` and `attempt.image_part_plan` in addition to the
four common commands. The host owns multipart capture, replay, memory limits,
temporary files, and streamed base64; raw images are never copied into ABI
metadata.

`attempt.image_edit_plan` receives metadata
`{"image_count":1,"mask_count":0}` and a raw UTF-8 JSON array of multipart text
fields, preserving their order:

```json
[{"name":"model","value":"selected"},{"name":"prompt","value":"Edit this"}]
```

The result must select one explicit `body_mode`:

| Output metadata | Raw output body | Host behavior |
| --- | --- | --- |
| `{"body_mode":"replay_multipart"}` | Empty | Replay the captured multipart body, or rebuild only the selected model/ignored fields; preserve image files, masks, and boundary |
| `{"body_mode":"json_base64","prefix_bytes":123}` | Concatenated JSON prefix and suffix | Split at byte offset `prefix_bytes` and stream image fragments between those ranges |

Missing/unknown modes fail closed. `json_base64` is rejected whenever
`mask_count` is nonzero; ABI v1 provides no streamed mask projection. Use
`replay_multipart` for a provider requiring ordinary multipart/mask semantics.
The host enforces the resulting Content-Type after plugin header adaptation:
the exact captured multipart boundary or `application/json`, respectively.
Plugins cannot independently select a conflicting body encoding/header.

In `json_base64` mode, for each image, `attempt.image_part_plan` receives
`{"content_type":"image/png","file_name":"input.png","index":0}`; either of the
first two fields may be null, and `index` is zero-based. It returns metadata
`{"prefix":"...","suffix":"..."}`. These UTF-8 strings surround the base64
image bytes that the host streams directly from its spool. They must account
for JSON quoting and commas between images. Input/output raw bodies for the
part command are empty.

`replay_multipart` does not invoke the part planner, but a routable Images edit
manifest must still declare it. The current Codex provider selects
`json_base64`; this does not require generic providers to use that mode.

For `json_base64`, the host validates the assembled JSON structure using a bounded skeleton
without retaining encoded image contents; selected `model` must be preserved
and `service_tier` must not appear. Do not use these commands to log image
contents, filenames, multipart fields, or credentials. This contract does not
provide arbitrary plugin-authored multipart transformations.

## Bounded response adaptation (protocol 4)

These commands are synchronous, pure, and bounded. Do not perform I/O, retain
response content, or use per-request global state. The host owns status,
headers, framing, authentication, route selection and billing. It observes
original upstream input separately, before any response adaptation.
No adapter grants retry permission after upstream dispatch.

### `response.json/v1`

Input metadata:

```json
{"operation":"chat_completion","protocol":"non_stream","status":200}
```

The raw input body is the complete bounded upstream JSON response. Return
metadata `{}` and the adapted JSON in the separate raw output body. Both input
and output must be JSON objects no larger than `MAX_RESPONSE_JSON_BYTES`
(8 MiB). This buffer belongs to the JSON adapter. Observation does not
require one. The operation and client-visible format must stay unchanged.

### `response.event/v1`

Input metadata:

```json
{
  "operation":"chat_completion","protocol":"sse","status":200,
  "event":null,"id":null,"sequence":0,"state":{},"phase":"event"
}
```

The raw body is one decoded SSE **data payload**, not a network chunk or SSE
framing. Multiple `data:` lines are joined by the host with newlines. The host
owns parsing, line framing and transport backpressure. Comment-only or
data-less frames do not become arbitrary response events.

Return `ResponseEventOutput` metadata and an empty raw body:

```json
{
  "state":{"text_events":1},
  "events":[{"event":null,"data":"{\"choices\":[]}","id":null}]
}
```

`event` and `id` are nullable strings and cannot contain CR, LF or NUL. `data`
is a UTF-8 string; the host encodes embedded newlines as multiple SSE data
lines. Use explicit nulls when no event name/ID is supplied. The sequence is a
host-owned monotonically increasing event index; the state starts at `{}` for
each request and the returned object is passed to the next call on the same
pinned generation. It is ephemeral, never stored in the database or shared
between requests.

The host also invokes phase `finish` with an empty raw body before yielding
an actual terminal event. Finish must return `events:[]`; it cannot synthesize
a successful terminal, duplicate a terminal, or repair a truncated stream.
EOF without a terminal may invoke finish before failing, but is never success.
A successful Chat stream needs its actual `[DONE]`; a Responses stream needs
an actual terminal event. EOF alone is not success.

Hard limits:

| SDK constant | Limit |
| --- | --- |
| `MAX_RESPONSE_JSON_BYTES` | 8 MiB input/output JSON |
| `MAX_RESPONSE_EVENT_BYTES` | 1 MiB per input data payload/output event data |
| `MAX_RESPONSE_STATE_BYTES` | 64 KiB serialized JSON object state |
| `MAX_RESPONSE_OUTPUT_EVENTS` | 16 events per call |

The ABI's 1 MiB serialized metadata ceiling additionally bounds the aggregate
event result (JSON escaping counts toward that ceiling). SDK
`validate_bounds()` helpers check these shape/size constraints; they do not
replace host validation of raw-body emptiness or protected semantics.

Adapters may modify content text, not metering or completion semantics.
The host compares independently observed upstream and adapted protected
semantics. Recursive `usage`, `service_tier`, `id`, `model`, `type`, `status`, `error`,
`finish_reason`, `index`, `call_id`, `name`, `namespace`, and `role` fields cannot
be added, removed or changed. Inputs containing usage, terminal, sequence-number
or tool-call semantics must produce one corresponding output, not fan-out or
dropping. Content-only
events without those constraints may fan out within the output limits.
The original upstream response remains the financial source. JSON adaptation
failures produce sanitized HTTP errors. Streaming adaptation failures abort the
body; an error before headers flush can close the connection without an HTTP
status. Neither path retries or changes candidates. Native plugins remain
administrator-trusted code, not a sandbox.

## Response observation

`AttemptDescriptor.observation` applies to every transport of one operation.
Select a single `ObservationPlan` for the actual upstream format. Missing,
null or unknown plans fail preflight. The adapter mode is independent:
`passthrough` still runs the observer. The observer sees original upstream
bytes, not the adapter's output, and cannot replace bytes or authorize retries.

| Plan | Implementation |
| --- | --- |
| `{"parser":"general","format":"anthropic_messages"}` | Host runs the SDK's `GeneralObserver` without calling a plugin for each input. |
| `{"parser":"native","interface":"vendor.events/v1"}` | Plugin exports `ai_gateway_connector_observer_v1`. Preflight rejects a missing export. |

General formats are `open_ai_chat_completions`, `open_ai_responses`,
`open_ai_images` and `anthropic_messages`. The native `interface` identifies
an implementation inside the plugin. It must match `[a-z][a-z0-9_./-]{0,63}`.
It is not a filesystem path or a URL.

### Native observer ABI

`export_observer!(factory)` exports a separate `ObserverDescriptor`. It does
not extend the dispatch descriptor. The host checks ABI version 1, the exact
table size and non-null `open`, `push` and `close` pointers. See
the [C header](../include/ai_gateway_connector.h) for the table layout and status values.

`open` receives borrowed `ObserverStart` JSON. Return a new opaque handle or
null on failure. Choose the factory implementation from the declared
`interface`, operation and actual response wire. The host passes no request
credentials, pricing data or compiled settings through this table. Select a
settings-dependent interface in `attempt.describe/v2`.

```json
{
  "operation": "responses",
  "interface": "vendor.events/v1",
  "wire": "sse",
  "status": 200,
  "capture_diagnostics": false
}
```

`ObservationWire` serializes as `json`, `sse` or `web_socket`. The last value
is distinct from the descriptor protocol `websocket`. An operation that
normally streams can still receive a JSON error response.

| `push` kind | Rust input | Boundary |
| --- | --- | --- |
| 0 | `ObservationInput::Bytes` | Borrowed JSON or SSE bytes. A chunk can split a field or contain several events. |
| 1 | `ObservationInput::WebSocket` | One complete message. A nonempty snapshot must include its `websocket` event. |
| 2 | `ObservationInput::Eof` | Empty input at clean HTTP EOF. Finish any unterminated SSE frame and report missing required terminals. |

Input pointers expire on return. On success, `push` returns status 0 and a
borrowed `ByteSlice` containing a complete `Observation` snapshot. Return
`{NULL, 0}` if nothing changed. For WebSocket this means a fresh ordinary
parsed message, not a replay of the previous event. It changes neither the
active response identity nor metering. Always return a snapshot for control,
identity, state error, terminal, or unparseable messages.

The host reads the slice before the next `push` or `close`. It must not free
or modify it. A nonzero status indicates session failure. To report missing
usage, return a valid snapshot with `usage:null`. The SDK bounds each
input slice to 512 MiB and each start document and output snapshot to 1 MiB.
These are per-call ceilings, not response size limits.

The host pins the plugin generation, serializes access to one handle and may
move it between threads. Distinct attempts may run concurrently. After EOF or
failure only `close` is legal. The host closes each opened handle once, including
on retry, cancellation or disconnect. A separate short-lived session may
classify late WebSocket controls without changing accounting. `close` frees plugin-owned state and
must not synthesize a terminal or commit charges. Native code runs with host
privileges. No callback may block on I/O or unwind across the ABI.

### Snapshot contract

`ResponseObserver::push` returns `Option<&Observation>`. A new snapshot
replaces the previous one; it is not a patch. Accumulate deltas with checked
arithmetic inside the session. Replace cumulative counters instead of adding
them. Do not reuse state across attempts. Both sides validate native output.

| Field | Meaning and constraints |
| --- | --- |
| `model` | Actual upstream response model, trimmed, nonempty, no controls, at most 300 characters. It does not replace the priced client model. |
| `service_tier` | Explicit observed tier matching `[a-z][a-z0-9_-]{0,31}`. Omit `auto`. The host resolves the effective tier against the outbound request. |
| `usage`, `usage_invalid`, `usage_clamped` | Canonical counters or null. Set `usage_invalid` with null for malformed counts. Mark clamped subsets separately. Never invent zero usage. |
| `terminal`, `missing_terminal` | `completed`, `failed`, `interrupted` or null. Set `missing_terminal` only without a terminal. Only WebSocket can report `interrupted`. The host checks the interrupt correlation. |
| `error` | Optional `code` up to 100 bytes and `summary` up to 16 KiB. Strip control characters except tabs and newlines in summaries. Do not include secrets. |
| `websocket` | Current `WebSocketEvent`, not the previous message. Include identity, status, creation, completion, cancellation, control or state-loss facts as appropriate. |
| `oversized_sse_frame` | An event exceeded the ordinary frame buffer. This flag alone is not a failure. |
| `raw_usage`, `terminal_frame` | Diagnostic evidence only. Leave absent unless `capture_diagnostics` is true. The general observer omits evidence above 64 KiB per item. |

A successful SSE terminal with unknown usage can return this snapshot:

```json
{
  "model": null,
  "service_tier": null,
  "usage": null,
  "usage_clamped": false,
  "usage_invalid": false,
  "oversized_sse_frame": false,
  "error": null,
  "terminal": "completed",
  "websocket": null,
  "missing_terminal": false
}
```

A `WebSocketEvent` with `parsed:false` must otherwise be empty. Do not combine
conflicting roles. `created` can also be `metadata_only`. An optional status
must be 100 to 599. A response ID must be nonempty, free of controls and at
most 1024 bytes. `control` reports `accepted`, `rejected` or `metadata`.
`state_error` distinguishes `none`, `connection_limit_reached` and
`previous_response_not_found`. The host owns interrupt matching, connection
reuse, timeouts, cancellation and the final request outcome.

### Extending the general observer

`GeneralObserver::new(format, start)` handles incremental JSON, SSE framing,
WebSocket events, metadata, error summaries and usage. For successful
Responses and Anthropic SSE it reports `missing_terminal` on clean EOF without a terminal.
The first terminal freezes accounting. Failure to parse usage alone does not
stop a safely forwardable response or select another parser.

- `with_classifier` replaces event classification for decoded SSE JSON and
  WebSocket messages. Return `Ignore`, `Metadata`, `Progress`, `Complete`,
  `Failed`, `Invalid` or `Interrupted`. `Invalid` reports failure without
  accepting the event's counters. Classifiers do not receive non-JSON SSE
  sentinels. Implement `ResponseObserver` directly for other wire grammars.
- `with_projection_keys` adds `(parent, key)` pairs for oversized SSE JSON.
  Include intermediate parents as well as leaf fields. The general observer
  buffers at most 8 MiB of one SSE frame before switching to incremental
  projection. Large WebSocket messages use the same projection. Include fields
  required by your classifier in both transports.
- `with_text_deltas()` lets a custom classifier skip plain Responses text deltas.
  Text, item ID, indices, sequence number and obfuscation padding are allowed.
  Any other field forces classification.
- `with_websocket_controls` maps additional event names to `InterruptControl`.
  It does not authorize connection reuse or change the client protocol.

For JSON, `GeneralJsonScanner::next_field` emits model, tier or usage without
buffering the whole body. Drain the input until `None`, then call `finish`
only at clean EOF. A captured usage object above `MAX_USAGE_BYTES` (2 MiB)
invalidates usage. The scanner is not a whole-document validator.
`SseFrame::decode` borrows a single data line from a complete frame and joins
multiple data lines with newlines. A custom parser must bound its own state.

## Usage normalization

All five `CanonicalUsage` counters are nonnegative `i64` values. Each of
`cached_input_tokens` and `cache_write_tokens` must be at most `input_tokens`.
`reasoning_tokens` must be at most `output_tokens`. `CanonicalUsage::validate`
checks these relationships. No observation can supply a price or settlement
instruction. An invalid final summary must not restore an older valid count.

`parse_general_usage(format, &usage_object)` consumes a usage JSON object, not
an entire response. OpenAI input/output totals remain inclusive: cache and
reasoning counters are subsets, not additional totals. Chat preserves
`prompt_cache_hit_tokens` precedence over nested `cached_tokens`; input detail
`cache_write_tokens` precedes `cache_creation_tokens`. DeepSeek cache misses
never replace the authoritative `prompt_tokens` total.

Anthropic normalization adds `input_tokens`, `cache_read_input_tokens`, and
`cache_creation_input_tokens` with checked arithmetic. Missing optional
cache/detail counters default to zero. Missing mandatory totals, malformed
present counters, negative values and overflow return unknown usage (`None`).
The general parser clamps subset counters to their respective totals and
reports `was_clamped` through `parse_general_usage_with_diagnostics`.

The external counter semantics were verified on 2026-10-10:
[OpenAI prompt caching](https://developers.openai.com/api/docs/guides/prompt-caching)
describes cache-read/write subsets of input;
[DeepSeek Chat Completions](https://api-docs.deepseek.com/api/create-chat-completion/)
defines prompt totals as cache hits plus misses; and
[Anthropic prompt caching](https://platform.claude.com/docs/en/build-with-claude/prompt-caching)
defines its input count as excluding cache reads and writes. Those provider
definitions are distinct from the gateway's canonical counters and billing.

`GeneralUsageObserver::observe` merges the Anthropic stream's initial input
and cache counters with subsequent cumulative output totals. Use one instance
per attempt. `take_general_usage` moves a usage object out of a decoded event
without cloning it. Neither helper changes the client response.

## Host-managed OAuth

When any operation declares `auth_mode: "host_oauth"`, the manifest must list
all seven versioned OAuth commands. The host checks presence during attempt
preflight. `"channel_standard"` imposes no OAuth command requirements.

Bind a host OAuth credential from the same plugin to the channel. The
credential's allowed base URL must match the access base URL. For generic
OAuth connectors, the host injects `Authorization: Bearer <access_token>`
after `attempt.headers`; request adapter commands do not receive the token.
Codex uses the provider-specific header contract below.

| Command | Contract |
| --- | --- |
| `oauth.endpoints/v1` | `{}` → an object with `issuer` and any provider-specific endpoints. |
| `oauth.authorize_url/v1` | `endpoints`, PKCE `challenge`, `state` → authorization URL string. |
| `oauth.parse_callback/v1` | callback `url` → `{code, state}`. |
| `oauth.exchange_plan/v1` | `endpoints`, authorization `code`, PKCE `verifier` → POST plan. |
| `oauth.exchange_parse/v1` | HTTP `status` and raw response body → `access_token`, `refresh_token`, optional `id_token`. |
| `oauth.refresh_plan/v1` | `endpoints`, `refresh_token` → POST plan. |
| `oauth.refresh_parse/v1` | HTTP `status` and raw response body → one or more of `access_token`, `refresh_token`, `id_token`. |

Successful metadata uses `{"result": VALUE}`. Plan results contain `method`,
`url`, and string-to-string `headers`, with the HTTP payload in the separate
raw body. The host validates the state and restricts the authorization URL
and token requests to the issuer origin. It executes token requests without
redirects and applies response-header and idle timeouts and a 1 MiB response
limit. Provider protocol failures use `{"protocol_error": VALUE}` with an
empty body and ABI success status.

## Codex control adapter

The Codex host adapter uses the seven OAuth commands above and these
additional credential and maintenance commands.

| Commands | Purpose / input metadata |
| --- | --- |
| `parse_identity`, `parse_expiration` | `token` |
| `models_plan`, `quota_plan` | `endpoints`, `identity`, `access_token`, nullable `account_id`, `is_fedramp` |
| `quota_reset_plan` | Same credential context plus `redeem_request_id` |
| `models_parse`, `quota_parse`, `quota_reset_parse` | HTTP `status` and raw provider response body |

These commands use the same result and error envelopes and plan structure.
The host validates the credential and identity headers before dispatch.

## Errors and memory

For common-command failures return `PluginCallError` (ABI status 1), with a
1–64 character lowercase ASCII letter/digit/underscore code and an empty raw
body. The host discards the message. Generic adapters report sanitized connector
failures; Codex additionally recognizes specific operation-validation codes.
Do not encode arbitrary errors as successful metadata.

Respect the [ABI allocation, limits, panic, and sensitive-lifetime
rules](../README.md). In particular, input bytes are borrowed only during the
call. Dispatch outputs are separately owned and writable. The host wipes
them before plugin release. Observer output is borrowed as described above. Semantic `PluginOutput` fields transferred to a
caller are not automatically secret-erased; use `zeroize_json` and existing
secret wrappers when their owned contents are no longer needed.

## Implementation references

- [Generic host adapter](../../../src/application/connector.rs)
- [Codex data-plane adapter](../../../src/application/codex/attempt.rs)
- [Host OAuth protocol](../../../src/application/oauth/protocol.rs)
- [Codex control adapter](../../../src/application/codex/protocol.rs)
- [Multipart host adapter](../../../src/application/request_body.rs)
- [Runnable Responses example](../examples/responses.rs)
- [Runnable response adapter example](../examples/response_adapter.rs)
- [Runnable observer example](../examples/usage_parser.rs)
- [Response adapter host design](../../../docs/development/connector-response-adapters.md)
