# Connector SDK

> Status: Current command protocol 4, native ABI v1.

Build native connector libraries with this SDK, or use its C header to implement
the same ABI in another language. A connector prepares provider-specific requests and
interprets upstream responses. The gateway owns transport, admission,
persistence and billing. The built-in
`general` connector needs no separate library.

Start with a runnable example, then read the ownership and installation rules
before loading the library. A valid ABI descriptor is necessary but not sufficient:
a routable connector must also implement the [gateway command contract](docs/commands.md)
and match any provider-specific host adapter.

| Goal | Start with |
| --- | --- |
| Forward Responses without body reserialization | [Responses example](examples/responses.rs) |
| Adapt same-format Chat/Responses JSON or SSE text | [Response adapter example](examples/response_adapter.rs) |
| Observe raw responses without rewriting them | [Observer example](examples/usage_parser.rs) |
| Implement the native boundary directly | [C ABI and allocation](#c-abi-and-allocation) and [C header](include/ai_gateway_connector.h) |
| Install and activate a trusted artifact | [Installation and trust](#installation-and-trust) |

Native code runs with gateway privileges. ABI checks, artifact digests and
settings validation do **not** sandbox it; review the [trust boundary](#installation-and-trust)
before using third-party libraries.

## Rust implementation

Build a separate crate with `[lib] crate-type = ["cdylib"]` and dependencies on
`ai-gateway-connector-sdk` and `serde_json`. The SDK requires neither an HTTP
client nor an asynchronous runtime.

The [Responses example](examples/responses.rs) is a complete generic connector:
it declares and implements all four required `attempt.*` commands, preserves
raw JSON request bytes, and leaves credential injection to the gateway.

```sh
# From the gateway repository root:
cargo build --locked -p ai-gateway-connector-sdk --example responses
cargo test --locked -p ai-gateway-connector-sdk --example responses
```

On Linux the built example is `target/debug/examples/libresponses.so`.
Package a protected mode-`0444` copy with its manifest, build information,
checksums and licenses under the configured plugin directory. Then create a
matching upstream access/capability with operation `responses` and normal
gateway-managed credentials. The example appends `/v1/responses` to the
configured base URL (including any base path); for example,
`https://upstream.example` becomes `https://upstream.example/v1/responses`.
It supports `non_stream` and `sse`, not WebSocket or Images.

The [response adapter example](examples/response_adapter.rs) declares protocol 4
and explicitly opts into same-format Chat Completions and Responses JSON/SSE
response adaptation:

```sh
cargo build --locked -p ai-gateway-connector-sdk --example response_adapter
cargo test --locked -p ai-gateway-connector-sdk --all-targets
```

Its Linux library is `target/debug/examples/libresponse_adapter.so`, with ID
`example-response-adapter`. Declarative schema 1 settings are `label` (string,
maximum 128 characters, default `adapted:`), `mode` (`normal`, `invalid`, or
`metering_tamper`, default `normal`), and `supported_protocols` (`both`,
`non_stream`, or `sse`, default `both`). The negative modes are deliberately
invalid **test fixtures**, not examples of permissible production adaptation.
Normal mode modifies content text only, keeps usage/terminal events unchanged,
and emits no events on finish. JSON uses `label + text`; SSE text deltas use
`label + request-local text-event count + ":" + text`, starting at 1.
See the [response contract](docs/commands.md#bounded-response-adaptation-protocol-4)
and [host design](../../docs/development/connector-response-adapters.md) for
limits, state isolation, and implementation status.

## Response observation

Return an `observation` plan from `attempt.describe/v2` for every operation.
Choose it by the upstream interface, independently of the `response` mode:

- For a standard format, use `{"parser":"general","format":"open_ai_responses"}`.
  The host runs `GeneralObserver` locally. You do not need an observer export.
- For custom semantics, use `{"parser":"native","interface":"vendor.events/v1"}`.
  Export `export_observer!(factory)` alongside `export_plugin!(manifest, dispatch)`.
  The factory receives `ObserverStart` and returns `Option<Box<dyn ResponseObserver>>`.
  This box stays in the plugin. The host gets an opaque handle, never a Rust object.

A plugin can use `GeneralObserver::new` with `with_classifier` to replace
terminal rules, `with_projection_keys` to keep extra fields in oversized SSE
frames, and `with_websocket_controls` for additional control events. For a
different envelope, implement `ResponseObserver::push` directly. Reuse
`GeneralUsageObserver` for cumulative counters or `parse_general_usage` for
one complete usage object. Do not estimate missing counts or return prices.

The [observer example](examples/usage_parser.rs), ID `example-usage-parser`,
forwards Chat and Responses unchanged. Its `profile` setting selects a local
OpenAI observer by default. `anthropic` selects the local Anthropic observer.
`custom` opens the same Anthropic observer inside the plugin through the
native table. The tests split input across calls and reject an unknown
interface. See the [observation contract](docs/commands.md#response-observation)
for snapshot semantics, error handling and limits.

```sh
cargo build --locked -p ai-gateway-connector-sdk --example usage_parser
cargo test --locked -p ai-gateway-connector-sdk --example usage_parser
cargo test --locked -p ai-gateway-connector-host observer::tests
```

For an unpublished SDK, follow the [local Codex build steps](../../docs/development/connector-plugins.md#验收边界).
Pin the SDK commit in the connector repository before building a release.
Upgrade or roll back the gateway and connector together.

## Dispatch ownership

The host may call dispatch concurrently. Implementations must be thread-safe,
must not retain borrowed host memory, and must finish synchronous calls promptly.
Dispatch receives a JSON **object** for small control fields and a separate raw
body. Binary bodies need not be encoded as JSON. Successful output metadata is
also a JSON object. No Rust object, allocator, trait object, or `Future` crosses
the ABI.

## C ABI and allocation

[`include/ai_gateway_connector.h`](include/ai_gateway_connector.h) defines the
required entry point, `ai_gateway_connector_entry_v1`. The entry function
returns an immutable process-lived descriptor containing ABI version, exact
structure size, manifest JSON bytes, dispatch, and buffer release pointers.
The descriptor and functions must remain valid for the process lifetime.
The host and library must target the same platform architecture and C calling
convention; the ABI is not a wire protocol.

The optional `ai_gateway_connector_observer_v1` entry point returns a separate
[observer table](docs/commands.md#native-observer-abi). Its output slices are
borrowed, not dispatch allocations. Never pass them to `free_buffer`.

For dispatch, lengths are unsigned 64-bit integers. Inputs are borrowed until dispatch
returns. A zero-length input may have a null pointer. Dispatch initializes
both output buffers on **every** return path. Empty output buffers must use
`{NULL, 0}`; nonempty buffers must be distinct allocations, readable for their
declared lengths, and released only by the originating library's `free_buffer`.
The host copies outputs before calling that release function exactly once
per output buffer, including empty buffers. Output allocations must be writable;
the host zeroizes their bytes before release, so `free_buffer` must not depend
on their contents. The Rust SDK also zeroizes allocations in its release
function. No function may unwind into C.

Statuses:

| Integer | Meaning | Output |
| --- | --- | --- |
| 0 | Success | JSON object metadata and raw body |
| 1 | Plugin error | `{"code":"lowercase_code","message":"..."}` and empty body |
| 2 | Panic contained by SDK | Empty buffers |
| 3 | Invalid input/output or size exceeded | Empty buffers |

Error codes contain 1–64 lowercase ASCII letters, digits, or underscores.
The host discards error messages and exposes only the code for typed mapping;
it must not log metadata, bodies, credentials, or provider error messages.
Rust export helpers catch unwinding panics from manifest/dispatch. An
abort-on-panic build, allocator failure, segmentation fault, or hang cannot be
contained.

The SDK installs one delegating panic hook and suppresses panic payload output
only on threads currently inside an ABI call. Other threads and non-ABI panics
retain the previous hook. Plugin implementations must not replace that hook:
doing so can expose credentials embedded in panic payloads.

## Sensitive data lifetime

The host zeroizes its serialized metadata scratch bytes and wipes validated
dispatch output allocations before release. The SDK owns and wipes its native
observation output buffer on replacement or session drop. The SDK wipes owned output
JSON strings/keys and temporary output bodies after serialization or rejection.
`PluginOutput` debug formatting is redacted.

`zeroize_json(&mut Value)` is available to hosts/providers for owned JSON once
parsing is complete. Callers own successful `PluginOutput` fields and must
retain credentials only inside their existing secret-storage boundaries; the
struct does not erase fields automatically because ownership can transfer to
HTTP requests or typed domain values. Dispatch takes ownership of parsed input
metadata, so providers must erase secret-bearing strings/keys when no longer
needed. Borrowed host inputs are never modified.

These measures are **not a full-memory zeroization guarantee**: serde parsing,
serialization growth, JSON clones, HTTP buffers, panic payloads, and transferred
typed values may create other allocations outside this boundary. An abort,
malformed foreign pointer, or native plugin misbehavior can bypass cleanup.

## Limits and versions

| Boundary | Limit |
| --- | --- |
| Manifest | 64 KiB |
| Input/output metadata | 1 MiB |
| Raw body | 512 MiB |
| Command | 128 bytes |
| Native library image | 256 MiB |

These ABI ceilings do not replace the smaller settings, usage and response
limits in the [command contract](docs/commands.md).

All manifests require `id`, `version`, `protocol_version: 4`, `operations`, and
`commands`; omitted or unknown fields fail closed. Each routable plugin supplies
a descriptor for every declared operation. The native C ABI remains version 1.
IDs match `[a-z][a-z0-9_-]{0,63}`; `general` is reserved. Version is
nonempty printable ASCII (at most 128 bytes). Operations and commands must be
nonempty unique strings using ASCII letters, digits, `_`, `-`, `.`, `/`;
there may be at most 64 operations and 256 commands.

## Installation and trust

Linux is the initial supported host. `[plugins].directory` selects an absolute
normalized artifact store; active IDs, digests and settings are managed
separately from process TOML. Libraries must be regular files
owned by root or the gateway effective user with **no write permission bits**
(for example mode `0444`). Ancestor directories must be root/gateway-owned,
not group/other writable, and not symlinks. A symlink library is rejected.
Build output must be installed/copied into an appropriately protected path;
do not configure writable build artifacts.

Before loading any executable code the host copies the opened image to a
Linux memfd, hashes the copied bytes, verifies the pin, and seals the image
against writes and size changes. It then loads that same sealed image through
`/proc/self/fd`; replacing or modifying the installation path cannot change the
verified image. Keep plugin dependencies available through trusted system
loader paths; `$ORIGIN`-relative dependencies are not supported by this image
loading scheme. The pin covers the plugin image, not its transitive native
dependencies; avoid provider-specific dynamic dependencies where practical.

Libraries and their image file descriptors remain loaded until process exit,
including after descriptor validation fails. Hot activation uses immutable
configured generations, not `dlclose` or in-place file replacement. Each
request pins one generation. A process retains at most 64 attempted native
images totaling at most 1 GiB; failed native loads count, and reaching the
ceiling requires a maintenance restart before further native images can load.
Configuration-only generations reuse the same library. Missing plugins are not
downloaded automatically.

Packages use a single top-level directory in a bounded `.tar.gz` archive:
`manifest.json` contains `PluginManifest`, and `build-info.json` identifies
`schema_version: 1`, `connector_abi: 1`, `connector_version`, `target`, the
basename `library`, and its `library_sha256`. `SHA256SUMS` covers every regular
file other than itself. Project `LICENSE`, `THIRD_PARTY_NOTICES.md`, and
dependency license files under `LICENSES/` accompany the package. Extra
build-provenance properties are allowed in build information.

Installation rejects links, devices, sparse files, duplicate/noncanonical
paths, incomplete checksums and mismatched platform metadata. Archives and
expanded data are limited to 512 MiB, each member to 256 MiB, and the entry
count to 10,000. Installation does not execute the discovered library or
activate it. Successful packages are atomically installed below
`artifacts/<plugin-id>/<library-sha256>/`; explicit activation checks the
exported manifest against the package manifest.

**This is a trust boundary, not a sandbox.** Loading executes native constructors
before the descriptor can be inspected. A pinned plugin has the gateway's
privileges and can read credentials, access the network/filesystem, create
threads, terminate the process, or corrupt memory. Length/shape validation
detects ordinary contract errors, not forged pointers or malicious native code.
Malformed output allocations are deliberately not freed when their ownership
cannot be validated. Install only reviewed, administrator-trusted artifacts.
