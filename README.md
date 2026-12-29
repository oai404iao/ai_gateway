<div align="center">
  <img src="assets/logo.svg" width="84" height="84" alt="ai-gateway logo">
  <p><strong>Self-hosted OpenAI-compatible AI gateway with smart routing, session affinity, metering, and an embedded Console.</strong></p>
  <p><a href="https://github.com/oai404iao/ai_gateway/releases"><img src="https://img.shields.io/github/v/release/oai404iao/ai_gateway?style=flat-square" alt="Release"></a> <a href="LICENSE"><img src="https://img.shields.io/badge/license-AGPL--3.0--only-blue?style=flat-square" alt="License"></a> <img src="https://img.shields.io/badge/runtime-Go%20%2B%20React-00ADD8?style=flat-square" alt="Go + React"> <img src="https://img.shields.io/badge/db-PostgreSQL%20%7C%20SQLite-336791?style=flat-square" alt="PostgreSQL | SQLite"></p>
  <p><a href="README.zh-CN.md">简体中文</a> · <a href="docs/README.md">Documentation</a> · <a href="docs/user/quickstart.md">Quickstart</a> · <a href="https://github.com/oai404iao/ai_gateway/releases">Releases</a></p>
</div>

# ai-gateway

> Status: Current.

`ai-gateway` exposes a single OpenAI-compatible base URL in front of multiple upstreams. Issue your own API keys, define client-facing model names, route each operation to upstream channels, track exact usage and subscription quotas, and manage everything from a built-in Web Console—packaged into one Go binary.

## Highlights

- **Unified Data Plane** — One OpenAI-compatible endpoint for Chat Completions, Responses (HTTP/SSE and WebSocket), Image generation/editing, and Codex standalone web search.
- **Per-Operation Routing & Session Affinity** — Independent routing rules per operation, sticky session binding across turns, and automatic client/session recognition.
- **Built-in Providers** — Native Go support for OpenAI-compatible upstreams (`general`) and Codex accounts (`codex`), with an optional isolated Rust transport service.
- **Metering, Soft Quotas & Embedded Console** — Per-model and service-tier pricing, subscription window spend/quota tracking, detailed request logs, and an embedded React Console.
- **Flexible Storage** — PostgreSQL by default for production, plus single-host [SQLite](docs/user/sqlite.md) support on Linux.

## Supported Operations

| Operation | Endpoint | Transport |
| --- | --- | --- |
| Chat Completions | `/v1/chat/completions` | HTTP (non-streaming & SSE) |
| Responses | `/v1/responses` | HTTP (non-streaming & SSE) · WebSocket |
| Image Generation | `/v1/images/generations` | HTTP JSON |
| Image Editing | `/v1/images/edits` | HTTP multipart |
| Standalone Web Search | `/v1/alpha/search` | HTTP JSON (Codex extension) |

See [Call the Public API](docs/user/data-plane.md) and [Protocol Compatibility](docs/reference/openai-compatibility.md) for full details.

## Quick Start

### 1. Prebuilt Linux Binary (Fastest)

Download the latest release archive and `SHA256SUMS` from [Releases](https://github.com/oai404iao/ai_gateway/releases), then verify and extract:

```bash
sha256sum -c SHA256SUMS
tar -xzf ai-gateway-*.tar.gz
./ai-gateway --version
```

The binary embeds the Console (served on a separate port—put it behind an HTTPS reverse proxy in production). Follow the [Local Quickstart](docs/user/quickstart.md) to initialize PostgreSQL (or [SQLite](docs/user/sqlite.md)), configure your first upstream, and send a test request.

### 2. Server Deployment (Docker Compose)

Deploy the `v0.16.0+` Go gateway release image or build a local image from source via [Production Deployment](docs/user/production-deployment.md).

> **Note:** Start fresh deployments on an empty database. The Go gateway applies incremental migrations only to databases on the current Go baseline and refuses incompatible schemas without rewriting history (see [Upgrades & Recovery](docs/user/upgrades.md)). Older `v0.15.3` tags belong to the legacy Rust gateway.

### 3. Build from Source

`make build` requires Go and pnpm (no Rust toolchain needed):

```bash
make build
./bin/ai-gateway --version
```

<details>
<summary><strong>Optional: Isolated Rust Transport Service</strong></summary>

Both `general` and `codex` upstreams use Go by default. To enable the optional [Rust transport](docs/user/connector-plugins.md) on Linux, install `rustup` and a C compiler, then run:

```bash
make build-transport
mkdir -p -m 0700 /run/ai-gateway
./bin/gateway-transport /run/ai-gateway/transport.sock
```

Run `make verify-transport` to verify both Go and Rust transports against local mock upstreams.

</details>

## Documentation

| Topic | Guides |
| --- | --- |
| **Getting Started** | [Local Quickstart](docs/user/quickstart.md) · [Production Deployment](docs/user/production-deployment.md) · [SQLite](docs/user/sqlite.md) · [Upgrades & Recovery](docs/user/upgrades.md) |
| **Routing & Protocols** | [Routing Rules](docs/user/routing.md) · [Session Routing](docs/user/session-routing.md) · [Codex](docs/user/codex.md) · [WebSocket](docs/user/websocket.md) · [Public API](docs/user/data-plane.md) · [Compatibility](docs/reference/openai-compatibility.md) |
| **Console & Billing** | [Users & Keys](docs/user/console.md) · [Pricing & Soft Quotas](docs/user/billing.md) · [Request Logs & Observability](docs/user/observability.md) |
| **Security & Development** | [Credentials & Backups](docs/user/security.md) · [Rust Transport](docs/user/connector-plugins.md) · [Development Setup](docs/development/getting-started.md) · [All Docs](docs/README.md) |

## License

`ai-gateway` is licensed under [GNU Affero General Public License v3.0 only](LICENSE) (`AGPL-3.0-only`). If users interact with a modified version over a network, section 13 requires offering them its corresponding source. Third-party notices are listed in [`LICENSES/`](LICENSES/) and [`web/console/NOTICES.md`](web/console/NOTICES.md).
