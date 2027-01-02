<div align="center">
  <img src="assets/logo.svg" width="84" height="84" alt="ai-gateway logo">
  <p><strong>Self-hosted OpenAI-compatible AI gateway with smart routing, session affinity, metering, and an embedded Console.</strong></p>
  <p><a href="https://github.com/oai404iao/ai_gateway/releases"><img src="https://img.shields.io/github/v/release/oai404iao/ai_gateway?style=flat-square" alt="Release"></a> <a href="LICENSE"><img src="https://img.shields.io/badge/license-AGPL--3.0--only-blue?style=flat-square" alt="License"></a> <img src="https://img.shields.io/badge/runtime-Go%20%2B%20React-00ADD8?style=flat-square" alt="Go + React"> <img src="https://img.shields.io/badge/db-PostgreSQL%20%7C%20SQLite-336791?style=flat-square" alt="PostgreSQL | SQLite"></p>
  <p><a href="README.zh-CN.md">简体中文</a> · <a href="docs/README.md">Documentation</a> · <a href="docs/user/quickstart.md">Quickstart</a> · <a href="https://github.com/oai404iao/ai_gateway/releases">Releases</a></p>
</div>

# ai-gateway

> Status: Current.

Use the embedded Console to issue API keys, name client-facing models and route each operation to upstream channels. The gateway can keep a session on one channel across turns. Set prices by model and service tier, track subscription quotas and inspect request logs. Settlement records determine charges even when logs are missing.

The Go binary uses PostgreSQL by default and also supports [SQLite](docs/user/sqlite.md) on a single Linux host.

## Supported Operations

| Operation | Endpoint | Transport |
| --- | --- | --- |
| Chat Completions | `/v1/chat/completions` | HTTP (non-streaming & SSE) |
| Responses | `/v1/responses` | HTTP (non-streaming & SSE) · WebSocket |
| Anthropic Messages | `/v1/messages` | HTTP JSON or SSE |
| Gemini | `/v1beta/models/{model}:generateContent` or `/v1beta/models/{model}:streamGenerateContent?alt=sse` | HTTP JSON or SSE |
| Image Generation | `/v1/images/generations` | HTTP JSON |
| Image Editing | `/v1/images/edits` | HTTP multipart |
| Standalone Web Search | `/v1/alpha/search` | HTTP JSON (Codex extension) |

See [Public API](docs/user/data-plane.md), [Cross-protocol routing](docs/user/cross-protocol-and-scripts.md) and [OpenAI compatibility](docs/reference/openai-compatibility.md).

## Quick Start

### Prebuilt Linux binary

Download the Linux archive and `SHA256SUMS` from the same [release](https://github.com/oai404iao/ai_gateway/releases) into an empty directory. Run these commands there:

```bash
sha256sum -c SHA256SUMS && tar -xzf ai-gateway-v*-linux-*.tar.gz
cd ai-gateway-v*-linux-*/
./ai-gateway --version
```

Follow the [quickstart](docs/user/quickstart.md) to initialize PostgreSQL, configure an upstream and send a test request. For a file database, use the [SQLite guide](docs/user/sqlite.md). In production, put the separate Console port behind an HTTPS reverse proxy.

### Docker Compose

Use the [production deployment guide](docs/user/production-deployment.md) to pull a release image or build one locally. Start new deployments with an empty database. For an existing database, [check migration compatibility and back up before upgrading](docs/user/upgrades.md).

### Build from source

Install [Go, Node.js and pnpm](docs/development/getting-started.md), then run:

```bash
pnpm --dir web/console install --frozen-lockfile
make build
./bin/ai-gateway --version
```

<details>
<summary><strong>Optional: Isolated Rust Transport Service</strong></summary>

General upstreams (`general`) and Codex accounts (`codex`) use Go by default. To run the [Rust transport](docs/user/connector-plugins.md) on Linux, install `rustup` and a C compiler, then run:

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
