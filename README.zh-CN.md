<div align="center">
  <img src="assets/logo.svg" width="84" height="84" alt="ai-gateway 标志">
  <p><strong>自托管 OpenAI 兼容 AI 网关：统一路由、会话粘性、精细计费与内置管理控制台。</strong></p>
  <p><a href="https://github.com/oai404iao/ai_gateway/releases"><img src="https://img.shields.io/github/v/release/oai404iao/ai_gateway?style=flat-square" alt="Release"></a> <a href="LICENSE"><img src="https://img.shields.io/badge/license-AGPL--3.0--only-blue?style=flat-square" alt="License"></a> <img src="https://img.shields.io/badge/runtime-Go%20%2B%20React-00ADD8?style=flat-square" alt="Go + React"> <img src="https://img.shields.io/badge/db-PostgreSQL%20%7C%20SQLite-336791?style=flat-square" alt="PostgreSQL | SQLite"></p>
  <p><a href="README.md">English</a> · <a href="docs/README.md">文档总览</a> · <a href="docs/user/quickstart.md">快速开始</a> · <a href="https://github.com/oai404iao/ai_gateway/releases">发行版</a></p>
</div>

# ai-gateway

> 状态：当前。

在内置 Console 中签发 API Key、定义客户端模型名，按操作选择上游渠道。多轮会话可绑定同一渠道。你可以按模型和服务档位定价、跟踪订阅额度、查看请求日志。日志可能缺失，扣费以结算回执为准。

网关和 Console 打包为一个 Go 二进制文件。默认使用 PostgreSQL，Linux 单机也支持 [SQLite](docs/user/sqlite.md)。

## 支持的操作

| 客户端操作 | 接口路径 | 传输方式 |
| --- | --- | --- |
| Chat Completions | `/v1/chat/completions` | HTTP（非流式 / SSE 流式） |
| Responses | `/v1/responses` | HTTP（非流式 / SSE 流式）· WebSocket |
| Anthropic Messages | `/v1/messages` | HTTP JSON 或 SSE |
| Gemini | `/v1beta/models/{model}:generateContent` 或 `/v1beta/models/{model}:streamGenerateContent?alt=sse` | HTTP JSON 或 SSE |
| 图片生成 | `/v1/images/generations` | HTTP JSON |
| 图片编辑 | `/v1/images/edits` | HTTP multipart |
| 独立网页搜索 | `/v1/alpha/search` | HTTP JSON（Codex 扩展） |

详见[调用公共 API](docs/user/data-plane.md)、[跨协议路由](docs/user/cross-protocol-and-scripts.md)和 [OpenAI 兼容范围](docs/reference/openai-compatibility.md)。

## 快速开始

### 预编译 Linux 二进制

从[同一发行版](https://github.com/oai404iao/ai_gateway/releases)下载 Linux 归档包和 `SHA256SUMS` 到空目录，在该目录执行：

```bash
sha256sum -c SHA256SUMS && tar -xzf ai-gateway-v*-linux-*.tar.gz
cd ai-gateway-v*-linux-*/
./ai-gateway --version
```

按[快速开始](docs/user/quickstart.md)初始化 PostgreSQL、配置首个上游渠道并发出第一条请求。使用文件数据库请看 [SQLite 指南](docs/user/sqlite.md)。Console 独立监听，生产环境请通过 HTTPS 反向代理访问。

### Docker Compose

按[生产部署指南](docs/user/production-deployment.md)拉取发行镜像或从源码构建本地镜像。新部署请使用空库。已有数据库请先[核对迁移兼容性并备份](docs/user/upgrades.md)。

### 从源码构建

安装 [Go、Node.js 和 pnpm](docs/development/getting-started.md) 后执行：

```bash
pnpm --dir web/console install --frozen-lockfile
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
