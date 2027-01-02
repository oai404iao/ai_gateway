# Changelog

All notable changes to this project are documented in this file.

The format follows Keep a Changelog, and this project uses Semantic
Versioning.

## [Unreleased]

## [0.16.4] - 2027-01-02

### Changed

- **Console UI & admin workflows:** Improved usage reporting, log inspection, form draft protection across refreshes, and overall console ergonomics.

### Fixed

- **Responses WS continuation & delta matching:** Preserved sequenced metadata, completed output, and client replay matching across SSE-to-WS continuations, and recorded bridge reason diagnostics in logs and database migrations.
- **Settled usage & backend reliability:** Protected settled usage records and fixed backend financial queue and SQLite/PostgreSQL consistency issues.

## [0.16.3] - 2027-01-01

### Fixed

- **Codex quota scientific-notation balance parsing:** Normalize scientific-notation decimals (such as `"0E-10"`) returned by `/wham/usage` before quota validation so credential quota maintenance does not fail with `quota_read_failed`.

## [0.16.2] - 2026-12-30

### Added

- **Credential-scoped session identity mapping (`#332`, `#336`):** Added persistent per-credential session, thread, turn, window, and cache-key mapping across HTTP, SSE, and WebSocket relays, preserving billing rules, header renames, WS continuations, and symmetric history `turn_id` restoration.
- **Per-credential proxy association (`#333`):** Associated upstream proxies directly with credentials instead of accesses.
- **Extended billing modes & multi-source pricing sync (`#334`):** Added `per_image`, `per_second`, and `per_request` model billing modes alongside Vercel AI Gateway and LiteLLM pricing sync providers.
- **Anthropic Messages & Gemini GenerateContent protocols (`#335`):** Added native standard Anthropic Messages (`/v1/messages`) and Gemini GenerateContent (`/v1beta/models/...`, `/v1/models/...`) relay protocols.

### Fixed

- **Metering, pricing sync, and credential routing regressions (`#337`):** Fixed edge cases in duration/request metering, pricing sync previews, and credential-scoped routing.

## [0.16.1] - 2026-12-30

### Fixed

- **Codex `service_tier` billing and logging (`#328`):** Use the requested `service_tier` for Codex channels when upstream responses always report `"default"`.
- **Codex wire-header client & session identification (`#329`):** Identify Codex-compatible wire requests (including `pi-codex` standalone `web_search` and `responses`) from `x-codex-turn-metadata` / Codex wire headers so stable session extraction succeeds without requiring a Codex `User-Agent`.
- **Console post-Go UI polish (`#326`):** Fixed copy, i18n, and diagnostics layout regressions in the embedded React Console.

### Changed

- **Subscription quota progress & window spend (`#327`):** Restored backend window `cost_amount` aggregation, frontend period spend / estimated total quota progress bars, and cleaned up non-subscription routing basis display.
- **Documentation & CI (`#324`, `#325`, `#330`):** Rewrote `README.md` and `README.zh-CN.md`, and accelerated Go Postgres, relay, and Console CI runs.

## [0.16.0] - 2026-12-29

### Upgrade notice

- **Breaking cutover to the Go gateway (`#307`, `#314`):** Start with an empty PostgreSQL database or a new SQLite path (`0001_baseline.sql`). Neither the `v0.15.3` Rust release nor earlier Go development databases support in-place upgrades; incompatible migration histories fail startup. Drain the old service with the old binary, keep a complete backup, and see the [upgrades and recovery guide](docs/user/upgrades.md).
- **Single instance & updated configuration (`#314`):** Run one gateway per database and reserve an extra direct PostgreSQL connection for the runtime lock. Replace legacy plugin and disk-journal TOML settings using `config.example.toml`. The optional [Rust transport](docs/user/connector-plugins.md) ships separately from the gateway image and release archive.
- **Console API changes (`#314`):** Provider settings replace plugin administration, `/console/v1/me/quotas` replaces `/console/v1/me/codex-quotas`, and logical-channel `PUT` requests require the full policy with `If-Match`. Review raw diagnostic capture settings before serving traffic.

### Added

- **Built-in providers & optional Rust transport (`#314`):** Run `general` and `codex` providers directly in the Go gateway with Go networking by default, or delegate inference and maintenance traffic independently to the standalone Rust transport over a Unix socket. Manage OAuth credentials, quota history, and Codex identity in Console.
- **Durable accounting intents & atomic settlement (`#314`):** Persist a request intent before paid dispatch and commit usage facts, a unique settlement receipt, account/API-key updates, and intent retirement atomically. Retry frozen financial events under the same UUID without replaying upstream calls.
- **Session, client-scope & quota-aware routing (`#314`):** Route by client scope, session binding, credential quota, Credits policy, and passive health; recheck eligibility on retries and WebSocket continuations. Added channel session headers, outbound metadata filtering, General `User-Agent` overrides, topology route-decision/recovery views, and session-grouped request logs.

### Changed

- **Go gateway architecture (`#307`, `#314`):** Replaced the Rust gateway runtime with Go while embedding the React Console, bounding concurrent requests, image staging, uploads, and downstream WebSockets, and separating upstream completion from downstream delivery in reporting.
- **Dependency upgrades & CI acceleration (`#322`):** Upgraded Go modules (including `go-sqlite3` `0.39.0` and `pgx/v5` `5.14.0`), Rust transport crates (`tokio` `1.55.1`, `rustls` `0.23.49`, `hyper` `1.13.1`), Console packages (`@hookform/resolvers` 7, `motion` 15, `@tanstack/react-table` 9, Vite `8.4.6`), and SHA-pinned GitHub Actions; sharded Console unit/browser jobs and parallelized embedded E2E/parity and relay race tests.

## [0.15.3] - 2026-12-18

### Upgrade notice

- **Breaking configuration change (#301):** [Remove obsolete TOML settings before upgrading](https://github.com/oai404iao/ai_gateway/blob/v0.15.3/docs/user/production-configuration.md#升级前清理旧配置). The gateway rejects those keys at startup. Existing database settings are preserved, but custom request limits, model sync settings and diagnostic retention in TOML are not imported. Reapply them in Console before serving traffic. Back up diagnostic files you need before starting the new version, which defaults to seven days of retention.

### Added

- Request logs show the requested model above the upstream and response models. The gateway reads the reported model from JSON, SSE and WebSocket responses without changing billing. Historical logs have no response model (#302).
- Native connectors can declare host-managed OAuth, request context headers and retry capabilities. The host now supports OAuth credentials and authorization flows for plugins beyond Codex (#291).

### Changed

- HTTP JSON requests and image edit bodies and files now default to 128 MiB each. WebSocket messages and frames default to 16 MiB. Administrators can change these limits and restore defaults per section in Console.

## [0.15.2] - 2026-12-09

### Added

- **Floating card drawers & workspace aggregation APIs (`#271`, `#272`):** Unified Console list actions and admin workspaces into guarded floating card drawers with ETag conflict handling and `GET /console/v1/{models,routing/logical-channels,plugins}/{id}/workspace` aggregation endpoints.
- **Executable repository & CI guards (`#285`):** Added automated guards for Console formatting, UI primitives, storage isolation, PostgreSQL/SQLite migration parity, and SHA-pinned GitHub Actions.

### Changed

- **Billing pipeline & `service_tier` normalization (`#270`, `#284`):** Normalized the `service_tier` billing pipeline, replaced `fast_mode` with `service_tier` (including PostgreSQL/SQLite migration `0004` and legacy multiplier migration), dropped full-resource `PUT` system settings, and raised usage/WebSocket caps while cutting hot-path clones.
- **Dependency & CI updates (`#286`, `#287`, `#288`, `#289`):** Applied Dependabot updates across Rust and Console dependencies (including `fast-uri` `3.1.9`) and streamlined GitHub Actions workflows with parallelized Playwright and system E2E jobs.
- **Codebase & documentation cleanup (`#270`, `#285`):** Removed dead Rust/Console code and orphaned i18n keys, synced v0.15 deployment and Console documentation, and pruned redundant agent instructions.

### Fixed

- **Response observation & spool compatibility (`#284`):** Hardened outbound upstream request inspection, pre-patch SSE observation, and v10/v11 spool compatibility.

## [0.15.1] - 2026-12-03

### Added

- **`models.dev` `service_tiers` sync (`#267`):** Synced catalog `service_tiers` pricing into `advanced_billing.service_tiers` during `models.dev` model catalog imports.

### Fixed

- **Large `usage` parsing & `usage.attribution` stripping (`#268`):** Removed the 64 KiB rejection in general usage parsing, preserved projected known token fields on oversized Responses SSE frames, raised `TopLevelUsageScanner` limit to 2 MiB for non-streaming JSON, skipped `succeeded_without_usage` anomaly diagnostics for `web_search`, and stripped bulky `usage.attribution` / `response.usage.attribution` fields from OpenAI Responses SSE, WebSocket, and non-streaming JSON payloads before forwarding to clients.

## [0.15.0] - 2026-12-03

### Added

- **Raw response diagnostics (`#263`):** Added dual-mode zero-redaction raw upstream response diagnostics capture with Console UI support for diagnostics system settings and admin request-log diagnostics inspection.
- **Per-model `service_tiers` & Codex `/v1/models` (`#264`):** Added per-model `service_tiers` validation and actual-tier billing, Codex-compatible `/v1/models` with `ETag`/`304` support, and Console UI `service_tiers` editor, badges, and Codex `client_capabilities` overrides.

### Changed

- **Validation relaxations (`#263`):** Relaxed backend request/response validations.

### Removed

- **Legacy WebSocket toggles & `filter_fast_mode` (`#265`):** Removed legacy system/user WebSocket enable toggles and per-user-group `filter_fast_mode`.

## [0.14.0] - 2026-12-02

### Removed

- **Native plugins:** The gateway requires an explicit command protocol 3 manifest and operation descriptors. Replace protocol 1/2 plugins before upgrading. The native ABI remains version 1.
- **Storage (breaking):** Start with an empty PostgreSQL or SQLite database and a new dedicated spool. Previous database histories, backup formats from those databases, and older request journals are not upgraded or replayed. Drain outstanding work with the original gateway before cutover; retain the database and spool together to recover the old installation. See the [storage transition guide](docs/user/upgrades.md).
- Pending OAuth flows no longer store a redundant redirect URI. The plugin validates callback URLs and specifies the redirect URI during token exchange.
- Request logs use `request_protocol` (`non_stream`, `sse`, or `websocket`); `request_logs.streamed`, `request_logs.attempts`, `api_keys.last_used_at`, and `audit_logs.source_ip_prefix` are no longer stored.
- Console API keys do not have an `allowed_api_formats` field; key permissions, channel grants and operation routes determine access.
- **Console clients:** Use `PATCH /console/v1/users/{id}` with `If-Match` to update a user. The deprecated full-resource `PUT` now returns `405`.
- **Console bookmarks:** Retired management URLs no longer redirect. Open model setup and price sync under `/admin/models`, channel groups under `/admin/routing/channels?view=groups`, and Codex accounts under `/admin/routing/upstream-credentials?connector=codex`.
- **Codex imports:** Native ai-gateway bundles must have numeric `version: 3`. Unsupported bundles produce no credential or proxy drafts. CLIProxyAPI and Sub2API imports are unchanged apart from removal of the obsolete weight warning.

### Changed

- **Codex plugin inputs:** Identity preparation now receives only the session, thread and window headers it uses, and body adaptation no longer receives upstream authentication material. The gateway still verifies the credentials used for dispatch.
- **Authorization change:** API keys that select a channel group now follow its membership automatically, including keys previously limited to a subset of that group. Moving a channel out removes group-derived access but not a separate direct grant. [Review existing group selections when upgrading.](docs/user/upgrades.md)
- **Console reporting:** Request logs display the requested model and upstream model; exact model filters and cost-report model rows use the requested identifier. System cost filters and channel totals now use logical channels across capabilities. The `codex_credential_id` filter and per-format/group fields on cost channel rows have been removed; credential quota history remains available.
- The [Console](docs/user/console.md) now opens on a personal usage overview for both users and administrators. Use the shared navigation to follow model trends into request logs, manage API keys, or change account settings. Global reports and gateway configuration remain in the administrator-only management area.
- Browse management pages by task or search for a setting directly. Resource lists and selectors show names by default; full request IDs remain available in log details for troubleshooting.
- **Console UI/UX redesign (`#261`):** Redesigned the Console with 5-domain dual-scope navigation, Command Palette 2.0, Routing Topology Overview, an Observability Workbench for request logs, and per-section System Settings `PATCH` updates.

### Fixed

- Codex refreshes that return no token update no longer advance the credential's refresh timestamp or generation.
- Editing a client model no longer overwrites its catalog source JSON unless you explicitly replace it. A conflicting save no longer reports a reload that did not happen.
- Creating an upstream credential from a connector tab keeps that connector selected. Changing a plugin's active state refreshes the routing and credential forms' connector choices.
- Standalone search validates channel timeouts against the search deadline, not the ordinary Responses deadline. Multipart errors from third-party Images plugins no longer claim Codex-specific limits.

## [0.13.0] - 2026-11-20

### Added

- [Onboard a model across providers](docs/user/routing.md#多个上游接入同一模型) in one reviewed Console transaction, or independently append a wire model to selected capabilities and add routing candidates to an existing priced model.

- Correlate HTTP and Responses WebSocket retry, dispatch, and completion traces with the
  logical request log ID. Candidate selection and send attempts are separate counts;
  an additional attempt does not create a second customer charge.
- Add a versioned C ABI connector SDK, SHA-pinned Linux plugin loader and
  administrator connector inventory. Third-party connectors can declare
  supported existing operations and use explicitly scoped static credentials.
- Publish Codex protocol implementation from the independent
  `ai-gateway-connectors` repository, with its own native-library release pipeline.
- Add directory-managed native artifacts, asynchronous installation jobs,
  password-confirmed plugin management, generic plugin settings forms and
  immutable runtime generations for enable/disable and compatible hot upgrades.

### Changed

- **Breaking:** Console catalog imports now require the selected rows' preview tokens.
  If a selected catalog entry or its local model version is stale, the whole batch is
  rejected. [Fetch a fresh preview](docs/user/billing.md#导入目录价格) before applying it.
- **Breaking:** Codex now requires a separately installed compatible plugin (command
  protocol 3 or legacy protocol 2) and a `[plugins].directory` configuration. Gateway images and archives do not
  bundle it; there is no built-in Codex fallback. `general` remains built in.
- Preserve credential and financial identities while migrating connector IDs
  and static credential ownership in PostgreSQL 0070 / SQLite 0010.
  Prepare the plugin before upgrading existing Codex installations.
- Move all five Codex settings out of system settings through PostgreSQL 0071 /
  SQLite 0011; the plugin owns defaults, validation, installation identities and
  privacy/body/Header policy. Existing values migrate without changing credentials
  or financial state; installation and activation remain explicit administrator actions.
- Isolate WebSocket pools and OAuth state by plugin generation. Retain loaded
  native libraries until process exit rather than attempting unsafe hot unload.
- Reject `sec-websocket-*` custom authentication headers at configuration time
  because the host owns handshake fields. Explicit Cookie credentials remain
  supported; client/plugin Cookies remain blocked.

- Strip unknown top-level client request fields before forwarding; explicit rejections
  and connector-specific outbound policies still apply.

### Fixed

- Restore visual Body and Header transform editing for individual channel capabilities.
- Responses WebSocket continuations can reuse their eligible origin connection even after
  session affinity has moved to another candidate.

### Removed

- **Breaking:** Remove Codex sharing seats, window allowances, admission/WAL
  runtime, Console interfaces, and `[codex_sharing]` configuration.
  Ordered PostgreSQL/SQLite migrations disable previously protected channels
  and identity aliases before dropping dedicated sharing tables and columns.
  Ordinary Codex OAuth, quota visibility, credential reuse, metering facts,
  settlement receipts, and request history remain intact. Back up and stop all
  old instances before upgrading; review normal authorization before manually
  re-enabling affected channels. Old on-disk sharing WAL is inert and is not
  automatically deleted. See the [upgrade guide](docs/user/upgrades.md).

## [0.12.0] - 2026-09-23

### Added

- Add the complete Linux SQLite backend, with atomic migrations, exact financial
  settlement, Codex/sharing persistence, shared single-writer ownership, and
  offline `backup-sqlite` / `restore-sqlite` paired recovery.
- Ship SQLite support in container/release builds and run real browser/CLI system
  acceptance against both PostgreSQL and SQLite.
- Persist independent immutable metering facts and unique settlement receipts,
  allowing billing and sharing recovery to continue while log projection is delayed.
  Migration 0063 requires an offline cutover of all instances; direct binary rollback
  is not supported.
- Add root-level system E2E and shared protocol fixtures covering the embedded
  Console, pinned Codex/Pi tool cycles, crash recovery and isolated storage faults.

### Changed

- Separate reusable upstream credentials, network accesses, logical channels and
  operation capabilities. Route priced models through explicit capability/model
  candidates; keep Responses, Search, Images generation and Images edit independent.
- Replace legacy routing Console CRUD and configuration tables with the canonical
  topology. PostgreSQL 0065 / SQLite 0005 atomically transfer existing configuration
  and historical references at startup; stop old instances and back up before
  upgrading. Rollback requires the complete backup and matching binary.
- Persist fixed capability grants for API Key/Policy group and logical-channel
  selections. New capabilities or group members never silently expand existing
  authorization. Preserve Codex credential, quota, sharing and financial identities.

### Fixed

- Close incomplete PostgreSQL ingress COPY connections on cancellation, including
  cancellation before the COPY stream is returned, instead of returning a busy socket to the pool.
- Require synchronously durable request-log admission before client dispatch.
  Reserve terminal recovery slots, reject unavailable/full logging with
  `503 request_log_unavailable`, and replay complete terminals idempotently.
  Interrupted requests without terminal evidence remain pending reconciliation,
  without fabricated usage, zero-cost settlement or a user freeze.
- Preserve deleted pricing-model reference guards after capability migration, and
  withdraw a deleted model's candidates so its tombstone cannot permanently block
  retiring an otherwise unused capability.

## [0.11.1] - 2026-09-15

### Added

- Add configurable 4xx/5xx HTTP status failover for replayable ordinary
  Connector requests. Retries exclude the exact channel/model candidate, so a
  different model on the same physical channel remains eligible.

### Changed

- Flatten protocol routing tiers into independently weighted
  `(channel, upstream model)` candidates. Channels may repeat with different
  models or across priorities; Channel Groups now act only as a Console
  bulk-add shortcut whose current members are expanded before save. Migration
  0062 performs the stop-the-world schema cutover and snapshots legacy
  all-group targets.

### Fixed

- Return the generic `426 websocket_unavailable` fallback contract whenever
  Responses WebSocket forwarding is disabled or cannot establish an upstream
  WebSocket, without exposing internal route or credential state. Reject
  connection-local incremental requests with `404 previous_response_not_found`
  when their exact upstream socket has been lost, and discard/recover cleanly
  from provider connection-limit and missing-response errors without replaying
  requests inside the Gateway.
- Apply contiguous database migrations pending at process startup in one
  PostgreSQL transaction, so a later migration failure rolls back earlier
  migrations in the same batch. Historical PostgreSQL enum-value commit
  barriers remain the only required batch boundaries.
- Make failed and cancelled requests cost zero even when partial usage was
  observed. Migration 0061 normalizes historical logs, refunds already-settled
  user/API-Key charges, and lets Codex sharing reconcile old zero-cost failures.

## [0.11.0] - 2026-09-14

### Added

- Opt-in single-instance Codex sharing with fixed seats, provider-aligned USD
  window allowances, credential-pinned routing, durable pre-dispatch
  reservations and idempotent settlement, administrator management and private
  member usage pages. Sharing search fails closed until monetary usage exists.
- Codex pool-wide sharing-only access mode, with unbound-credential and identity
  alias protection, synchronized Responses/Images controls and versioned Console editing.
- Irreversible soft deletion for users, user groups, and API Keys. User deletion
  now erases Key secrets, custom-group deletion reassigns members and disables
  registration codes, and owners can delete Keys from the Console.
- Irreversible tombstones for ordinary Channels and Channel Groups, with an
  authoritative deletion-impact preview, changed-impact reconfirmation,
  automatic routing/API Key/Policy/quota unbinding, empty-rule normalization,
  secret and transform erasure, and dedicated lifecycle protection for
  provider-managed Codex resources.
- Irreversible priced-model tombstones that disable and hide protocol routes,
  clear scheduled-test pricing references, release client model IDs for new
  UUIDs, preserve historical request facts, and complete the shared Console
  deletion experience.

### Security

- Stop including synthetic fixture secrets in audit-test failure messages,
  add batch-input limit regression coverage, and record per-alert CodeQL
  triage evidence without weakening the scan configuration.
- Update Console transitive dependency overrides for `fast-uri` to 3.1.6,
  `hono` to 4.13.5, and `js-yaml` to 4.3.2, addressing seven dependency
  advisories involving URL interpretation, output paths, and YAML resource
  consumption.
- Update `nanoid` to 3.3.18 and `qs` to 6.16.0 to resolve three additional
  denial-of-service advisories identified by the full dependency audit.

### Changed

- Replace flat per-format model rules with at most one routing profile per
  priced client model and protocol children whose formats are immutable. Route
  targets now select their own advertised upstream wire models while billing
  remains attached to the client pricing model; migration 0057 preserves
  protocol UUIDs, rejects legacy client aliases, and requires a coordinated
  stop-the-world cutover.
- Simplify Console model setup into focused pricing-model, Channel, and
  hierarchical protocol-routing views. Scheduled Channel probes now pair an
  independently selected pricing model with their upstream test model, and
  remain unavailable for Images and provider-managed Channels.
- Decouple Codex sharing seats from user groups, allow cars to start with
  vacant seats, and split self-service API Key targets into seat-owned sharing
  credentials versus ordinary API Key Policy groups/channels. A sharing-only
  Key can now be created without an assigned policy; migration 0056 preserves
  prior group-authorized sharing access as explicit channel targets.
- Split Console system settings into expandable sidebar categories with
  deep links and isolated forms.
- Remove MCP endpoints, adapters, Console management, runtime settings, and
  build dependencies. Migration 0053 removes definitions and settings while
  retaining historical usage as client requests; old durable logs remain
  replayable. Standalone search and Images HTTP endpoints are unchanged.
- Return `426 websocket_unavailable` when Responses has no eligible WebSocket
  route, allowing Codex HTTP fallback instead of terminal server-overload
  errors. Reject upgrades early when the API key has no available WS route;
  preserve model-specific errors after upgrade and avoid gateway-side replay.
- Make Rust 1.97.1 the sole supported and CI-validated toolchain, removing the
  lower-version Cargo metadata promise and duplicate compatibility job.

### Fixed

- Preserve caller session, thread, request, window, and turn metadata on Codex
  standalone Images and Search requests using the Responses identity rules.
  Fill only missing identities, retain installation/workspace privacy
  normalization, and keep the standalone body formats and Images no-retry
  boundary unchanged.
- Preserve valid image-turn headers instead of replacing them. MCP Images now
  explicitly requests PNG/JSON output and generates per-call image-turn IDs;
  MCP Search sends structured commands without inventing conversation input.

## [0.10.6] - 2026-09-07

### Changed

- Move routing priority, weighted strategy, and channel weights from shared
  channel groups/channels/Codex credentials into ordered model-rule tiers.
  Rules can dynamically include all current and future group channels with a
  default weight plus overrides, or select explicit weighted channels; newly
  authored assignments start at weight 100. API-key authorization remains
  unchanged and Responses/Images assignments remain independent.
- Make migration `0052` a coordinated hard cutover that backfills legacy
  routing into normalized rule-tier tables, rejects latent same-tier strategy
  conflicts, and removes the old columns. Codex native credential exports are
  now version 2 without weight; imports ignore legacy or foreign weight fields
  with a warning.

### Added

- Add model-level weekly UTC peak/off-peak price windows with selectable start
  weekdays. They apply one non-overlapping uniform multiplier at logical
  request start, compose with existing context/request/channel pricing, and
  preserve effective historical price snapshots.
- Add prominent model-list and model-detail pricing actions plus a responsive
  two-column Console pricing workspace with exact decimal reference-price
  multiplication, weekday-aware UTC windows, and a DeepSeek peak-pricing
  preset.
- Mark request-log costs with a `Peak` badge when the immutable request-time
  billing decision selected a weekly UTC multiplier above one.
- Add a guided Console model-setup workspace that unifies channel groups,
  supplier endpoints, upstream models, pricing, and published model rules,
  with safe supplier/model copy flows and configuration-health guidance.

### Fixed

- Allow `x-responsesapi-include-timing-metrics` through the shared client
  Header policy and the Codex Responses HTTP/SSE and WebSocket outbound
  policies.

## [0.10.5] - 2026-08-19

### Added

- Show estimated total quota for current and historical Codex quota windows in
  the user Console and administrator credential views, calculated from period
  spend divided by the provider-reported used percentage.
- Make the managed Codex connector's `originator`, client version, and
  `User-Agent` configurable through Console System settings, and preserve the
  declared Codex Responses beta, routing, and turn-state headers.

## [0.10.4] - 2026-08-13

### Added

- Let user groups silently filter client `service_tier` requests so Fast
  metadata and service-tier billing multipliers are not applied, and let
  administrators manage a user's personal Responses WebSocket preference from
  the user detail page.
- Show the credential-wide Gateway-calculated USD spend for current and
  historical Codex quota windows in both user quota views and administrator
  credential management, aggregating all users and the credential's Responses
  and Images projections.

## [0.10.3] - 2026-08-12

### Changed

- Add a channel-group **Request compression** setting. `default` keeps
  identity JSON and remains the default for every group; Responses groups can
  opt into Zstandard level 3, which sends `Content-Encoding: zstd` and
  `Content-Type: application/json`. WebSocket, standalone search, and Images
  requests remain uncompressed.
- Accept Zstandard-compressed client bodies on `POST /v1/responses`, with both
  encoded and decoded sizes bounded by the configured JSON request limit.

## [0.10.2] - 2026-08-11

### Security

- Normalize Codex OAuth installation identifiers to a credential-scoped
  opaque UUID and replace reported local workspaces with a configurable
  synthetic Git workspace before forwarding. Codex Connect also replaces
  client `originator` and `User-Agent` values with the Gateway's fixed
  `codex_cli_rs` connector identity while preserving other Codex metadata and
  trace context.

### Added

- Fill missing safe Codex Connect request metadata for Responses HTTP,
  Responses WebSocket, and standalone web search, including
  `client_metadata`, cache/session/thread/turn/window identities, and
  compatibility headers. Administrators can configure the synthetic
  workspace path and HTTPS origin remote in Console System settings.

### Fixed

- Sample request-log database-pool pressure before backlog probes so health
  events and Console load snapshots do not count their own asynchronously
  returned SQLx connections as pool saturation.

## [0.10.1] - 2026-08-08

### Added

- Show compiled routing status and candidate counts in the Console, require
  confirmation before channel edits degrade enabled routes, and group model
  rules by upstream provider and model ID.
- Add request-log operation filtering and protocol-aware operation labels,
  truncate long routing and user names with full-value tooltips, and add a
  direct return-to-channels action to the Codex credential manager.

### Changed

- Allow administrators to intentionally publish disconnected or temporarily
  unavailable model rules while continuing to reject structural routing
  errors; omit disconnected rules from `/v1/models` and return
  `503 no_healthy_channel` for otherwise authorized direct requests.

### Fixed

- Coalesce Codex quota-window reset timestamps while usage remains at zero,
  hide legacy zero-to-zero official-reset misclassifications from quota
  history, and reduce scheduled quota polling from every 5 minutes to every
  15 minutes.

### Security

- Update Console tooling overrides to patched `js-yaml` 4.3.1 and
  `nanoid` 3.3.17.

## [0.10.0] - 2026-08-07

### Added

- Add non-streaming `POST /v1/alpha/search` forwarding for Codex standalone
  web search, reusing Responses routing while requiring an explicit channel
  capability, preserving Codex search metadata, supporting Codex OAuth target
  adaptation, and recording a distinct request-log operation.
- Add an optional MCP transport with stateless `2026-07-28` by default,
  complete opt-in process-local `2025-11-25` Session/SSE compatibility,
  PostgreSQL-backed transport settings and multi-instance endpoint registry,
  Console management, Gateway API-key authorization, managed Search `web.run`
  forwarding through the existing proxy core, and `request_source = "mcp"`
  attribution.
- Add the managed `image` MCP kind with Codex-compatible
  `image_gen.imagegen` generation and stateless editing, fixed single-image
  PNG/base64 output, instance-controlled model/background/quality/size, MCP
  `ImageContent`, explicit data-URL references, and independent request/result
  limits.
- Add administrator Console controls for the global MCP transport and for
  listing, creating, editing, and soft-deleting MCP instances, with
  kind-compatible model-rule selection, typed Search and Images settings,
  immutable endpoint identity, and ETag conflict handling.

### Changed

- Make full request-log pipeline INFO heartbeats opt-in and disabled by
  default, keep the Console system-load page as the primary live view, and
  emit one-shot warning/recovery events for stale ingress or settlement
  backlogs, sustained request-log database-pool saturation, and health-query
  outages.

### Fixed

- Accept the `2025-06-18` initialize/session negotiation used by Codex legacy
  MCP mode whenever `allow_legacy_2025_11_25` is enabled, while continuing to
  support complete `2025-11-25` sessions and stateless `2026-07-28` requests.
- Preserve target-scoped application INFO events while retaining the hard
  RMCP debug/trace payload cap.

### Security

- Validate MCP Host, Origin, strict modern per-request protocol metadata, and
  protocol-appropriate Session headers; strip client credentials before
  handler dispatch and cap RMCP payload-formatting trace targets at `info`.
- Validate generated image base64 and PNG signatures without returning or
  logging provider payloads, prompts, or image bytes.
- Restrict MCP image edits to five explicit PNG/JPEG/WebP base64 data URLs,
  verify declared content signatures, bound decoded per-image and total bytes,
  and stream them into the existing replayable multipart path without remote
  URL or filesystem access.

## [0.9.7] - 2026-08-05

### Added

- Allow the `thinking` and `enable_thinking` top-level Chat Completions
  extensions used by OpenAI-compatible providers, preserving their values
  unchanged for the selected upstream.

### Fixed

- Allow Codex HTTP Responses requests to retain top-level `client_metadata`
  through client ingress and Codex OAuth forwarding, matching the existing
  Responses WebSocket wire behavior.

### Security

- Update Console tooling dependency overrides for patched `fast-uri`,
  `brace-expansion`, and `hono` releases and restore a clean pnpm audit.

## [0.9.6] - 2026-08-04

### Fixed

- Keep common reverse-proxy and CDN forwarding metadata in the machine-readable
  client Header policy, reject those names for custom upstream authentication,
  and enforce the explicit ignore actions again at the final outbound boundary,
  so HTTP, Responses WebSocket, model-discovery, and scheduled-test requests
  cannot reintroduce the stripped metadata.
- Preserve startup compatibility for the `session_id` and `thread_id`
  session-affinity Header names documented before 0.9.5, while correcting the
  tracked configuration examples to canonical `session-id` and `thread-id`.

## [0.9.5] - 2026-08-04

### Added

- Add a machine-readable request allowlist contract covering client Headers,
  all public top-level request fields, and Codex OAuth outbound Headers and
  body fields.

### Changed

- Ignore unknown client Headers, reject unknown client top-level body fields,
  and apply a second explicit allow/ignore/reject policy after transforms for
  Codex Responses HTTP/WebSocket and Images requests.

### Fixed

- Parse Chat Completions usage consistently across OpenAI and DeepSeek
  non-streaming and SSE responses: preserve `completion_tokens` as total output,
  retain reasoning as a subset, prefer DeepSeek cache-hit fields when present,
  accept both OpenAI usage-only summary chunks and DeepSeek finish chunks, and
  show the full output total in Console request logs.
- Accept image edit forms that send `moderation=auto` and
  `output_format=png` by removing each value at its declared client or Codex
  compatibility layer while continuing to reject non-equivalent values.

## [0.9.4] - 2026-08-04

### Added

- Negotiate HTTP response compression independently on each proxy hop: advertise
  gzip, deflate, Brotli, and Zstandard upstream, incrementally decode supported
  single or stacked content codings for usage/error/SSE processing, and
  recompress eligible non-SSE downstream responses according to the client's
  `Accept-Encoding`.

### Changed

- Retain up to 16KiB of cleaned request-log error detail for failed
  non-streaming HTTP responses, SSE/Responses WebSocket terminal events, and
  gateway or transport failures, instead of recording only short structured
  SSE messages.
- Treat `Accept-Encoding` as a gateway-owned transport header instead of
  forwarding the downstream value to upstream channels; range requests use
  upstream identity coding, and unsupported upstream response codings fail
  before downstream response headers are sent.

## [0.9.3] - 2026-08-04

### Added

- Add a database-backed Images-specific response-header timeout, bootstrapped
  from `[upstream].images_response_header_timeout_seconds` with a 300-second
  default, while preserving channel-level timeout overrides.

## [0.9.2] - 2026-08-04

### Changed

- Move status monitoring from individual channels to channel groups, aggregate
  the public status report by group, and rename the Console/API routes to
  channel-group status.

## [0.9.1] - 2026-08-03

### Fixed

- Strip common reverse-proxy and CDN forwarding metadata from every upstream
  channel request, including Chat Completions, Responses HTTP/SSE/WebSocket,
  and Images generation/edit forwarding.

## [0.9.0] - 2026-08-03

### Added

- Add an administrator-only system cost-statistics API and Console page with
  global user, API Key, and channel filters plus channel-level breakdowns.
- Track primary and secondary Codex quota-window periods, distinguish natural,
  administrator reset-credit, and inferred OpenAI provider resets, and add
  Console reset controls plus period-to-cost drill-down across the credential's
  Responses and Images channels.

### Changed

- Keep personal request logs and cost statistics owner-scoped with identical
  fields and filters for users and administrators, and group administrator-
  specific request logs and cost analytics under the Console System section.

### Fixed

- Accept Codex OAuth credentials whose tokens omit `chatgpt_account_id`,
  identify those personal credentials by user ID, and omit the
  `ChatGPT-Account-ID` upstream header instead of rejecting Free/Pro-style
  token sets during OAuth completion or import. Migration
  `0040_codex_optional_account_id.sql` makes the stored workspace ID nullable.
- Strip the unsupported `max_output_tokens` field only after a Responses
  request selects a Codex OAuth channel, while preserving other unknown fields
  and the existing streaming-only boundary; normalize successful Codex HTTP
  responses to `text/event-stream`, and extend the opt-in real-upstream smoke
  to cover these provider adaptations through another `ai-gateway` instance.

## [0.8.1] - 2026-08-01

### Added

- Add administrator-assisted Console password recovery with server-generated
  24-hour temporary passwords, administrator reauthentication, immediate
  revocation of the previous password and Console sessions, password-change-
  only login sessions, and a forced browser flow that replaces the temporary
  credential before granting normal Console access.

## [0.8.0] - 2026-07-31

### Added

- Add the isolated `open_ai_images` format and non-streaming JSON
  `POST /v1/images/generations` forwarding for ordinary OpenAI-compatible
  channels, including format-scoped routing and permissions, top-level usage
  extraction, durable request-operation logging, Console configuration, and
  explicit no-retry/no-scheduled-probe safety boundaries.
- Project each Codex OAuth credential into separate Responses and Images
  managed channels in a shared connector pool, preserving existing Responses
  IDs while adding disabled-by-default Codex `gpt-image-2` generation routing,
  image-turn headers, shared token/quota refresh, and format-isolated health
  and authorization.
- Add non-streaming multipart `POST /v1/images/edits` forwarding with
  operation-specific limits, memory-to-anonymous-file replay, ordinary
  OpenAI-compatible passthrough/model-alias rebuilding, Codex data-URL JSON
  adaptation, no-retry safety, and Console spool-capacity metrics.

### Changed

- Require a coordinated old-binary shutdown before migration
  `0036_codex_images_projection.sql`; older binaries cannot compile the new
  Codex Images groups after that schema is applied.
- Extend the opt-in real-upstream smoke with message-array Responses inputs,
  optional independent Responses WebSocket URL/key settings, and optional
  Images generation/edit tests using a dedicated URL, key, and low-budget
  model, including output-artifact validation and sanitized per-operation
  timing.

## [0.7.0] - 2026-07-30

### Added

- Parse explicit OpenAI and DeepSeek reasoning-effort request fields plus
  OpenAI Priority processing into durable request logs, show ordered reasoning
  and Fast badges beside the model, and expose per-request output TPS as the
  third line of the Console duration cell.
- Add single and atomic batch Codex credential enable, disable, delete, and
  selected-export controls; deletion clears stored OAuth tokens while keeping
  a non-secret channel tombstone for historical references.
- Add Responses WebSocket forwarding to Codex OAuth Connect, including
  managed-channel capability migration, Codex handshake/body adaptation,
  sequential `previous_response_id` reuse, and credential-aware fail-closed
  routing.

### Fixed

- Identify Codex Business credentials by workspace and member so multiple
  users in the same Business workspace no longer overwrite one another during
  OAuth connection or token import.
- Restrict Pull Request CI and Security activity to open, update, and reopen
  events so merging and deleting the source branch cannot create a false
  failed `ci-gate`.

## [0.6.2] - 2026-07-30

### Changed

- Parallelize release-specific verification and native image builds, reuse the
  AMD64 container binary for release archives, trust the exact `main`
  `ci-gate`, and move ARM64 cache uploads out of the publishing critical path.
- Upgrade the SHA-pinned Docker login Action from v4.4.0 to v4.6.0 for GHCR
  publishing.

## [0.6.1] - 2026-07-30

### Fixed

- Stabilize passive-health integration tests by keeping refused TCP endpoints
  reserved so concurrently started test servers cannot reuse unavailable
  ports.
- Stabilize Console channel-detail tests by waiting for lazy-loaded forms to
  finish hydrating before assertions and interaction.
- Stabilize durable request-log recovery coverage by waiting for replay and
  settlement to finish before shutting down the restarted worker.

## [0.6.0] - 2026-07-30

### Added

- A statically linked in-process upstream connector registry and the first
  provider implementation, Codex OAuth Connect, with PKCE/token import,
  provider-managed Responses channels, per-credential proxies, serialized
  token refresh, in-place account reauthorization, quota-aware draining, and
  fail-closed Session-affinity credential continuity.
- Administrator Console APIs and a dedicated Codex credential page for
  connecting accounts, importing tokens, editing routing settings, refreshing
  tokens/quota, and reviewing account and rate-limit state.
- Administrator-initiated proxy diagnostics for unsaved proxy drafts,
  including observed egress IP, location, ISP/ASN, proxy and hosting flags,
  latency, and provider rate-limit state.

### Changed

- Identify Codex OAuth authorization, model/quota discovery, and Responses
  forwarding with the pinned `codex_cli_rs/0.146.0` client identity, and
  reorganize credential actions with accessible quota/token refresh controls.
- Harden GitHub development and release automation with a stable path-aware
  `ci-gate`, reusable Rust/Console/Playwright checks, dependency review,
  CodeQL scanning, write-restricted PR caches, protected `main`, and
  worktree-isolated development.

### Fixed

- Report Codex client version `0.146.0` independently from the Gateway package
  version so model discovery does not return an empty catalog for otherwise
  valid OAuth credentials.
- Force identity-encoded Codex SSE responses and classify successful Codex
  responses by the Connector contract, so terminal usage is parsed and
  completed client requests are not misreported as cancelled.
- Allow Console proxy records to persist the already-supported `socks4a` and
  `socks5h` remote-DNS schemes.
- Refetch Console request logs and cost statistics when users intentionally
  submit the same filters more than once.
- Keep existing channel transform templates visible while disabling inactive
  or API-incompatible choices with an explicit reason, and show each
  template's API format in the list.

## [0.5.1] - 2026-07-29

### Added

- Time to first token (TTFT) in Console request-log duration cells, displayed
  above total request duration with accessible labels.
- An apply-ready transform reference template that removes common reverse
  proxy and CDN forwarding metadata before requests reach the upstream.

### Changed

- Reworked the project README into a concise GitHub-facing overview with
  badges, a clearer quick start, improved documentation navigation, and a
  dedicated project logo.

## [0.5.0] - 2026-07-29

### Added

- Request protocol classification on user and administrator request logs,
  distinguishing non-streaming HTTP, SSE, and Responses WebSocket requests.
- Request-log reasoning-token extraction and persistence for Chat Completions
  and Responses, with a compact Console Tokens column that separates uncached
  input, cached input, non-reasoning output, and reasoning tokens.
- Device-aware Console login-session management with current-device markers,
  per-session sign-out, sign-out-all-other-devices, explicit active/expired/
  revoked states, and collapsible session history.
- OpenAI Responses WebSocket proxying on `/v1/responses`, including
  per-message authentication/admission/routing/logging, model and event
  transforms, HTTP/SOCKS proxy support, connection-local
  `previous_response_id` continuity, graceful process draining, and a bounded
  upstream WebSocket pool with Codex-compatible per-message deflate.
- Database-backed Responses WebSocket controls with explicit system, user, and
  channel opt-in; configurable idle-pool capacity and lifetimes; a personal
  settings page; channel capability controls; and current-process pool/session
  metrics on the administrator system-load page.

### Changed

- Unified Console request-log visibility: self-service views remain
  owner-scoped and redact user/channel identity for every role, while the
  administrator Operations view adds user and channel names without showing
  internal IDs. List and detail fields now use the same reduced presentation.

## [0.4.0] - 2026-07-27

### Added

- Self-service Console registration through administrator-managed reusable
  invitation codes with optional usage limits and expiry, adjustable user
  group and initial balance defaults, hash-only storage, and immediate login.
- Administrator-managed user groups with protected default user/admin groups,
  inherited API key policies, and optional per-user policy overrides.
- Atomic batch user updates for status, balance set/increase/decrease, API
  policy overrides, and group membership.
- Confirmed user deletion that anonymizes the account, revokes credentials,
  preserves request/audit ownership, and releases the email for reuse.
- A personal 365-day request-activity contribution calendar with active-day
  and streak summaries for every Console user.
- Periodic day, week, and month spend leaderboards backed by durable snapshots
  and refreshed asynchronously.
- A project-owned gateway mark shared by the Console brand and favicon.

### Changed

- Scheduled channel tests now record token usage and bill the hidden system
  administrator account using configured model prices, advanced billing rules,
  and channel multipliers.
- Request-log tables hide internal channel IDs while preserving them in the
  administrator detail view.
- Moved administrator system-load monitoring from Statistics to a dedicated
  page in the Operations navigation.

## [0.3.1] - 2026-07-25

### Added

- Partial administrator user updates, independent account/balance/status
  controls, and configurable initial balances for invited users.
- Safe invitation reissuance for never-activated users, including recovery
  from historically disabled pending accounts and revocation of older tokens.

### Fixed

- Preserve the `invited` state when administrators edit a pending user's
  profile or balance, so the invitation can still be activated.

## [0.3.0] - 2026-07-24

### Added

- Model-first routing that precompiles model-capable channel candidates and
  distinguishes inaccessible models from configured routes with no healthy
  channels.
- Administrator controls for inspecting and clearing active session-affinity
  cache entries, with audit logging.
- Channel enable, disable, and manual recovery actions with concurrency
  protection.
- Channel-aware request logs and cost statistics, including channel-group
  context, administrator filtering and aggregation, and server-enforced
  redaction for regular users.

### Changed

- Reworked runtime routing around dense channel and route slots, shared
  authorization profiles, precompiled accessible-route bitsets, and sharded
  atomic state.
- Reorganized dense Console settings and resource editors into responsive
  two-column cards while keeping wide model, rule, and JSON editors full width.

## [0.2.0] - 2026-07-24

### Added

- Administrator-managed API host URLs, displayed with copy controls on users'
  API Key pages.
- A public Console Channel status page in the left navigation.

### Changed

- Moved channel status out of Statistics; Statistics now focuses on cost
  analytics and administrator system load.

## [0.1.2] - 2026-07-23

### Changed

- Reworked tagged GHCR publishing to build AMD64 and ARM64 images in parallel
  on native GitHub-hosted runners, then merge their digests into the final
  multi-platform manifest.
- Split Docker build caches by architecture and pinned the architecture-neutral
  Console and `cargo-chef prepare` stages to the native build platform.
- Upgraded release artifact uploads to the Node.js 24-based
  `actions/upload-artifact` v7.

## [0.1.1] - 2026-07-23

### Added

- Per-channel billing multipliers applied to effective request price snapshots
  and settlement.
- Atomic, versioned batch channel updates in the Console API and web UI.
- Draft channel model discovery through the upstream OpenAI-compatible
  `/v1/models` endpoint, with searchable multi-select editing in the Console.

### Changed

- Migrated CI and tagged release automation from Gitea Actions to GitHub
  Actions, GitHub Releases, and GitHub Container Registry.
- Hardened and optimized GitHub Actions with immutable action references,
  least-privilege release jobs, pnpm and Docker caches, workspace-wide Rust
  checks, short-lived release artifacts, image metadata, and public-image
  provenance attestations.
- Added cargo-chef dependency layering to production image builds.
- Licensed the project under `AGPL-3.0-only`, with license metadata and
  required project and third-party notices included in release archives and
  production container images.

### Security

- Reviewed the repository's full Git history with Gitleaks and narrowly
  allowlisted the known-public Ed25519 fixture used only by Console integration
  tests.

## [0.1.0] - 2026-07-22

### Added

- OpenAI-compatible Chat Completions and Responses proxy routes with streaming
  forwarding, model routing, constrained transforms, and upstream
  authentication.
- PostgreSQL-backed control plane, JWT Console API, and embedded React Console
  UI for user and administrator workflows.
- Admission controls, passive health, pre-header failover, scheduled channel
  tests, automatic disable, and process-local session affinity.
- Durable request-log spooling, asynchronous database projection, usage
  extraction, USD settlement, statistics, and system load monitoring.
- Production Docker image, full-stack `docker-compose.prd.yaml`, release
  validation scripts, Gitea Actions CI, release assets, and optional container
  registry publication.
- Scope Codex sharing admission and spending to the actual sharing credential,
  allowing members to use other authorized ordinary channels with normal billing.
  Migration 0055 preserves existing seats, windows, spending, reservations and
  ledger identity; pausing a car no longer blocks ordinary routes.
