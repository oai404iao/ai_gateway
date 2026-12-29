<div align="center">
  <img src="assets/logo.svg" width="84" height="84" alt="ai-gateway 标志">
  <p><strong>自托管 OpenAI 兼容 AI 网关：统一路由、会话粘性、精细计费与内置管理控制台。</strong></p>
  <p><a href="https://github.com/oai404iao/ai_gateway/releases"><img src="https://img.shields.io/github/v/release/oai404iao/ai_gateway?style=flat-square" alt="Release"></a> <a href="LICENSE"><img src="https://img.shields.io/badge/license-AGPL--3.0--only-blue?style=flat-square" alt="License"></a> <img src="https://img.shields.io/badge/runtime-Go%20%2B%20React-00ADD8?style=flat-square" alt="Go + React"> <img src="https://img.shields.io/badge/db-PostgreSQL%20%7C%20SQLite-336791?style=flat-square" alt="PostgreSQL | SQLite"></p>
  <p><a href="README.md">English</a> · <a href="docs/README.md">文档总览</a> · <a href="docs/user/quickstart.md">快速开始</a> · <a href="https://github.com/oai404iao/ai_gateway/releases">发行版</a></p>
</div>

# ai-gateway

> 状态：当前。

`ai-gateway` 为多个上游模型服务提供统一的 OpenAI 兼容 Base URL。由你自主托管网关、签发 API Key、定义对外暴露的模型名，并在内置 Web Console 中完成路由编排、权限授权、单价计费与订阅额度追踪——全部打包在单个 Go 二进制文件中。

## 核心特性

- **统一数据面** — 通过单一 OpenAI 兼容入口调用 Chat Completions、Responses（HTTP/SSE 与 WebSocket）、图片生成/编辑及 Codex 独立网页搜索。
- **按操作路由与会话亲和** — 每种操作支持独立路由规则、跨轮次会话绑定，以及自动客户端与会话识别。
- **内置上游提供方** — 原生 Go 支持 OpenAI 兼容上游（`general`）与 Codex 账号（`codex`），并可选配独立的 Rust 传输服务。
- **计费、额度与内置 Console** — 支持按模型与服务档位计费、订阅窗口消费与额度追踪、完整请求日志，以及单文件内嵌的 React 管理后台。
- **灵活存储** — 生产环境默认使用 PostgreSQL，Linux 单机也支持零依赖的 [SQLite](docs/user/sqlite.md)。

## 支持的操作

| 客户端操作 | 接口路径 | 传输方式 |
| --- | --- | --- |
| Chat Completions | `/v1/chat/completions` | HTTP（非流式 / SSE 流式） |
| Responses | `/v1/responses` | HTTP（非流式 / SSE 流式）· WebSocket |
| 图片生成 | `/v1/images/generations` | HTTP JSON |
| 图片编辑 | `/v1/images/edits` | HTTP multipart |
| 独立网页搜索 | `/v1/alpha/search` | HTTP JSON（Codex 扩展） |

详见[调用公共 API](docs/user/data-plane.md) 与[协议兼容范围](docs/reference/openai-compatibility.md)。

## 快速开始

### 1. 预编译 Linux 二进制（最快）

从 [Releases](https://github.com/oai404iao/ai_gateway/releases) 下载最新归档包与 `SHA256SUMS`，校验并解压：

```bash
sha256sum -c SHA256SUMS
tar -xzf ai-gateway-*.tar.gz
./ai-gateway --version
```

二进制文件已内嵌 Console（独立端口监听，生产环境请置于 HTTPS 反向代理之后）。按[本地快速开始](docs/user/quickstart.md)初始化 PostgreSQL（或[使用 SQLite](docs/user/sqlite.md)）、配置首个上游渠道并发出第一条请求。

### 2. 服务器部署（Docker Compose）

直接使用 `v0.16.0+` Go 网关正式发行镜像，或参考[生产部署指南](docs/user/production-deployment.md)通过 Docker Compose 从源码构建本地镜像。

> **说明**：新部署请使用空库。Go 网关仅对当前 Go 基线的数据库执行增量升级，遇到不兼容库会直接拒绝启动而不改写迁移历史（详见[升级与恢复](docs/user/upgrades.md)）。早期的 `v0.15.3` 标签对应旧 Rust 网关。

### 3. 从源码构建

`make build` 仅需 Go 与 pnpm（不需要 Rust 工具链）：

```bash
make build
./bin/ai-gateway --version
```

<details>
<summary><strong>可选：独立 Rust 传输服务</strong></summary>

`general` 和 `codex` 默认使用 Go 传输。如需在 Linux 上启用可选的 [Rust 传输](docs/user/connector-plugins.md)，安装 `rustup` 和 C 编译器后运行：

```bash
make build-transport
mkdir -p -m 0700 /run/ai-gateway
./bin/gateway-transport /run/ai-gateway/transport.sock
```

运行 `make verify-transport` 可在本地模拟上游下同时验证 Go 与 Rust 两种传输实现。

</details>

## 文档导航

| 分类 | 文档 |
| --- | --- |
| **部署与入门** | [本地快速开始](docs/user/quickstart.md) · [生产部署](docs/user/production-deployment.md) · [SQLite 单机](docs/user/sqlite.md) · [升级与恢复](docs/user/upgrades.md) |
| **路由与协议** | [路由规则](docs/user/routing.md) · [会话路由](docs/user/session-routing.md) · [Codex 接入](docs/user/codex.md) · [WebSocket](docs/user/websocket.md) · [公共 API](docs/user/data-plane.md) · [协议兼容](docs/reference/openai-compatibility.md) |
| **控制台与计费** | [用户与密钥管理](docs/user/console.md) · [单价与软额度](docs/user/billing.md) · [请求日志与可观测性](docs/user/observability.md) |
| **安全与开发** | [凭证与备份安全](docs/user/security.md) · [Rust 传输](docs/user/connector-plugins.md) · [开发环境搭建](docs/development/getting-started.md) · [全部文档](docs/README.md) |

## 许可证

`ai-gateway` 采用 [GNU Affero General Public License v3.0 only](LICENSE)（`AGPL-3.0-only`）许可协议。用户通过网络与修改版交互时，第 13 条要求向其提供获取对应源码的方式。第三方再分发声明见 [`LICENSES/`](LICENSES/) 与 [`web/console/NOTICES.md`](web/console/NOTICES.md)。
