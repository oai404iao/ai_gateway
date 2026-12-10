# Gateway connector commands

> Status: Current SDK 0.2 command contract, native ABI v1.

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
| Advertise transport and adaptation support | [`attempt.describe/v1`](#attemptdescribev1-protocol-3) |
| Prepare outbound request bytes, target and headers | [`attempt.body`](#attemptbody), [`attempt.target`](#attempttarget), [`attempt.headers`](#attemptheaders) |
| Plan replayable multipart edits | [Images edit planning](#images-edit-planning) |
| Adapt same-format JSON or SSE content | [Response adaptation](#bounded-response-adaptation-protocol-3) |
| Select or implement a pure usage parser | [Usage normalization](#usage-normalization) |
| Declare host-managed OAuth support | [Host-managed OAuth](#host-managed-oauth) |
| Implement the provider-specific Codex lifecycle | [Codex control adapter](#codex-control-adapter) |

## Protocol versions

The native C ABI, manifest command protocol, and individual command suffixes are
separate compatibility layers:

| Layer | Version and behavior |
| --- | --- |
| Native ABI | `v1`: exported descriptor, buffers, dispatch and release functions |
| Manifest protocol 3 | Explicit transport descriptors, bounded response adaptation and optional usage selection |
| Versioned commands | Suffixes such as `/v1` define that command's schema, not the native ABI |

Every manifest must explicitly declare `protocol_version: 3`. Missing and unsupported versions fail before dispatch.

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
attempt.describe/v1
attempt.body
attempt.target
attempt.headers
```

`response.json/v1` and `response.event/v1` are required only when explicitly
selected by a protocol-3 descriptor. `usage.parse/v1` is required only when
that descriptor selects a plugin usage parser.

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

## `attempt.describe/v1` (protocol 3)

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
| `context_headers` | `[]` | List of incoming header names eligible for inclusion in the `attempt.context` input. |
| `capabilities.allows_automatic_retry` | `false` | Opt into HTTP retry subject to the operation, host retry policy and budget, and the affinity rule above. |

The host applies these defaults when reading older descriptors. The Rust SDK
emits all three fields when serializing `AttemptDescriptor`, even at their
defaults. Earlier protocol-3 hosts reject these fields as unknown.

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

## Bounded response adaptation (protocol 3)

These commands are synchronous, pure, and bounded. Do not perform I/O, retain
response content, or use per-request global state. The host owns status,
headers, framing, authentication, route selection, usage collection and billing.
No adapter grants retry permission after upstream dispatch.

### `response.json/v1`

Input metadata:

```json
{"operation":"chat_completion","protocol":"non_stream","status":200}
```

The raw input body is the complete bounded upstream JSON response. Return
metadata `{}` and the adapted JSON in the separate raw output body. Both input
and output must be JSON objects no larger than `MAX_RESPONSE_JSON_BYTES`
(8 MiB). The host buffers only an explicitly opted-in JSON response; pass-through
and streaming paths remain streaming. The operation and client-visible format
must stay unchanged.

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
semantics. Recursive `usage`, `id`, `model`, `type`, `status`, `error`,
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

## Usage normalization

An optional `AttemptDescriptor.usage` selects the actual upstream usage
interface for the pinned connector and operation. This selection does not
change the client format, persisted financial counters, billing formulas, or
historical facts. It does not require response-adapter commands:

```json
{"parser":"general","format":"anthropic_messages"}
```

The supported `UsageFormat` values are `open_ai_chat_completions`,
`open_ai_responses`, `open_ai_images`, and `anthropic_messages`. Missing or null
`usage` retains the host's existing connector/operation default. The host must
not infer an interface from similarly named usage fields or select one merely
because of the client's API format.

`parse_general_usage(format, &usage_object)` consumes a usage JSON object, not
an entire response. OpenAI input/output totals remain inclusive: cache and
reasoning counters are subsets, not additional totals. Chat preserves
`prompt_cache_hit_tokens` precedence over nested `cached_tokens`; input detail
`cache_write_tokens` precedes `cache_creation_tokens`. DeepSeek cache misses
never replace the authoritative `prompt_tokens` total.

Anthropic normalization adds `input_tokens`, `cache_read_input_tokens`, and
`cache_creation_input_tokens` with checked arithmetic. Missing optional
cache/detail counters default to zero. Missing mandatory totals, malformed
present counters, negative values, overflow, or counters exceeding their
respective totals return unknown usage (`None`). No cache-based guessing or
subtraction repairs invalid counters.

The external counter semantics were verified on 2026-10-10:
[OpenAI prompt caching](https://developers.openai.com/api/docs/guides/prompt-caching)
describes cache-read/write subsets of input;
[DeepSeek Chat Completions](https://api-docs.deepseek.com/api/create-chat-completion/)
defines prompt totals as cache hits plus misses; and
[Anthropic prompt caching](https://platform.claude.com/docs/en/build-with-claude/prompt-caching)
defines its input count as excluding cache reads and writes. Those provider
definitions are distinct from the gateway's canonical counters and billing.

### `usage.parse/v1`

For a provider-specific parser, declare the command and select:

```json
{"parser":"plugin","interface":"vendor.messages/v1"}
```

The host accepts `parser=plugin` only when the manifest also declares
`usage.parse/v1`; otherwise the protocol-3 descriptor is invalid.

`interface` is a nonempty identifier of at most 64 ASCII bytes, beginning with
a lowercase letter and containing lowercase letters, digits, `_`, `-`, `.`,
or `/`. It identifies an upstream interface, not a filesystem path or URL.
Input metadata is `UsageParseInput`:

```json
{"operation":"responses","interface":"vendor.messages/v1"}
```

The raw body is one usage JSON object of at most `MAX_USAGE_BYTES` (2 MiB).
The host owns bounded usage extraction, stream aggregation, and terminal
state. Parsing is synchronous and pure: no I/O, request-global state,
credentials, monetary calculations, or settlement side effects.
An immutable configured generation is pinned throughout the request.

Return `UsageParseOutput` metadata with an empty raw body:

```json
{
  "usage": {
    "input_tokens": 102,
    "cached_input_tokens": 90,
    "cache_write_tokens": 10,
    "output_tokens": 4,
    "reasoning_tokens": 0
  }
}
```

Return `{"usage":null}` for unknown usage. All five `CanonicalUsage` counters
are required nonnegative `i64` integers. Input totals include cached-input and
cache-write counters; output totals include reasoning. Cached input and cache
write must each be at most input, and reasoning at most output, preserving
the existing canonical validation contract. Invalid custom output is unknown,
not a raw-usage fallback or a new financial interpretation.
The SDK exposes `CanonicalUsage::validate`, `UsageDescriptor::validate_bounds`,
`UsageParseInput::validate_bounds`, and `UsageParseOutput::validate_bounds`.
The host independently checks output body emptiness and never accepts monetary
fields in the counter-only result.

## Host-managed OAuth

When any operation declares `auth_mode: "host_oauth"`, the manifest must list
all seven versioned OAuth commands. The host checks presence during attempt
preflight. `"channel_standard"` imposes no OAuth command requirements.

| Command | Contract |
| --- | --- |
| `oauth.endpoints/v1` | Describe the endpoints needed by the host to coordinate the OAuth flow. |
| `oauth.authorize_url/v1` | Build the authorization URL using the host's state and PKCE challenge. |
| `oauth.parse_callback/v1` | Extract the authorization code and state from the callback URL. The host validates state. |
| `oauth.exchange_plan/v1` | Plan the token exchange HTTP request from the authorization code and PKCE verifier. |
| `oauth.exchange_parse/v1` | Parse the exchange response from its HTTP status and raw body. |
| `oauth.refresh_plan/v1` | Plan the token refresh HTTP request from the current refresh token. |
| `oauth.refresh_parse/v1` | Parse the refresh response from its HTTP status and raw body. |

The host owns state, credential handling, and execution of exchange and refresh
requests. The existing Codex OAuth runtime uses the commands below.

## Codex control adapter

These commands are specific to connector ID `codex`; generic connectors do
not gain OAuth lifecycle behavior by declaring them. The current Codex host
adapter requires the following exact command set in addition to `attempt.*`:

| Commands | Purpose / input metadata |
| --- | --- |
| `endpoints` | `{}` → issuer, Responses base URL, and redirect URI |
| `authorize_url` | `endpoints`, PKCE `challenge`, OAuth `state`, configured `identity` |
| `parse_callback` | callback `url` |
| `parse_identity`, `parse_expiration` | `token` |
| `exchange_plan` | `endpoints`, authorization `code`, PKCE `verifier` |
| `refresh_plan` | `endpoints`, `refresh_token` |
| `models_plan`, `quota_plan` | `endpoints`, `identity`, `access_token`, nullable `account_id`, `is_fedramp` |
| `quota_reset_plan` | Same credential context plus `redeem_request_id` |
| `exchange_parse`, `refresh_parse`, `models_parse`, `quota_parse`, `quota_reset_parse` | HTTP `status`; raw body is the provider response |

Successful metadata uses `{"result": VALUE}`. Plan results are objects with
`method`, `url`, and string-to-string `headers`; their separate raw body holds
the outbound HTTP payload. The host validates URL/auth/identity constraints
and performs HTTP itself. Parse results must deserialize into the host's
corresponding token, identity, model, quota, or reset types.

Provider protocol failures use `{"protocol_error": VALUE}` with an empty body
and ABI success status, where `VALUE` is the shared Codex error representation.
This is distinct from ABI `PluginCallError`. The concrete result/error schemas
are coupled to the host Codex adapter and external connector release; neither
the generic loader nor ABI version alone establishes their compatibility.

## Errors and memory

For common-command failures return `PluginCallError` (ABI status 1), with a
1–64 character lowercase ASCII letter/digit/underscore code and an empty raw
body. The host discards the message. Generic adapters report sanitized connector
failures; Codex additionally recognizes specific operation-validation codes.
Do not encode arbitrary errors as successful metadata.

Respect the [ABI allocation, limits, panic, and sensitive-lifetime
rules](../README.md). In particular, input bytes are borrowed only during the
call, output allocations are separately owned and writable, and the host wipes
them before plugin release. Semantic `PluginOutput` fields transferred to a
caller are not automatically secret-erased; use `zeroize_json` and existing
secret wrappers when their owned contents are no longer needed.

## Implementation references

- [Generic host adapter](../../../src/application/connector.rs)
- [Codex data-plane adapter](../../../src/application/codex/attempt.rs)
- [Codex control adapter](../../../src/application/codex/protocol.rs)
- [Multipart host adapter](../../../src/application/request_body.rs)
- [Runnable Responses example](../examples/responses.rs)
- [Runnable response adapter example](../examples/response_adapter.rs)
- [Runnable usage parser example](../examples/usage_parser.rs)
- [Response adapter host design](../../../docs/development/connector-response-adapters.md)
