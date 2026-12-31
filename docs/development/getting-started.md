# 设置开发环境

> 状态：当前。面向修改和验证仓库的维护者。

本页帮助你准备源码、数据库和检查命令。只想运行网关，请使用[快速上手](../user/quickstart.md)
或[生产部署](../user/production-deployment.md)，不必安装全部开发工具。

## 准备工具

| 工具 | 用途与约束 |
| --- | --- |
| Go 1.27.5、Linux | 同一个程序支持 PostgreSQL 和 SQLite。普通构建不需要 Rust 或 C 编译器 |
| Docker Compose / PostgreSQL | PostgreSQL 集成测试与默认本地数据库 |
| OpenSSL | 本地数据库密码及 Console Ed25519 密钥 |
| Node.js 24、pnpm 12.23.0 | Console 开发、构建、组件与浏览器测试；生产不需要 Node 常驻 |
| Python 3.11+、C 编译器、Linux | 静态检查、发行与 Go race 测试；详见各自指南 |

```bash
git clone https://github.com/oai404iao/ai_gateway.git
cd ai_gateway
go version
go mod download
```

单人开发默认在 `main` 上修改。并行任务用独立 worktree 隔离，交付前在本地整合到 `main`。
不要重置或覆盖已有用户改动。下面的源码命令在当前工作树根目录运行。

## 准备本地配置与数据库

在全新的配置目录执行；已有文件时先检查，不要重新生成并覆盖密码或 JWT 密钥：

```bash
umask 077
mkdir -p ./config
openssl rand -hex 32 > ./config/postgres-password
chmod 600 ./config/postgres-password
cp config.example.toml ./config/config.toml
docker compose up -d
```

默认读取 `./config/config.toml`，相对路径以工作目录为准。不要提交密码和运行配置。两种供应商默认都不需要[外部传输服务](../user/connector-plugins.md)。

新建独立开发库，或使用已有的 Go 基线库。网关拒绝打开不兼容的非空库，详见[升级与恢复](../user/upgrades.md)。

若主 checkout 已运行开发 PostgreSQL，复用该实例，而不是从不同 worktree 启动争用固定端口的
Compose 项目。
新增 migration 的任务必须使用独立数据库，不能修改其他任务依赖的共享 schema。

```bash
go vet ./...
go run ./cmd/gateway
```

另一个终端运行 `curl -i http://127.0.0.1:3000/health`，应返回 `204 No Content`。
这只验证存活，不代表路由已就绪。启用 Console、创建管理员和首条路由的完整步骤见
[快速上手](../user/quickstart.md)。

## 找到修改位置

| 目录或文件 | 职责 |
| --- | --- |
| `cmd/gateway/`、`internal/config/` | 启动、配置、管理员命令和停机 |
| `internal/relay/`、`internal/ws/`、`internal/routing/` | HTTP、SSE、WebSocket 和路由快照 |
| `internal/provider/` | 供应商协议、认证和响应解析 |
| `internal/transport/` | HTTP 与 WebSocket 传输 |
| `internal/store/`、`migrations/` | 数据库生命周期、Go 基线和增量迁移 |
| `internal/ledger/`、`internal/billing/` | 持久意图、计量、结算和定价 |
| `internal/console/`、`web/console/` | 管理接口注册和 React 界面 |
| `e2e/go_parity/` | 接口契约、隔离双库、基线清单和不兼容履历拒绝测试 |

## 选择验证层级

涉及多个区域时合并对应检查，提交要求见 [`AGENTS.md`](../../AGENTS.md)。含 Console 构建或静态检查的命令先运行 `pnpm --dir web/console install --frozen-lockfile`。

| 修改内容 | 本地入口 |
| --- | --- |
| 工作树或指定路径 | `make feedback` |
| 完整本机预检 | `make verify-local` |
| 文档和工作流约束 | `make check-docs` |
| 常规静态检查 | `make check-fast` |
| 核心算法 | `make test-core` |
| 关键业务回归 | `make test-critical` |
| Gateway 完整测试与 Race | `make verify-go` |
| 双数据库黑盒验证 | `make verify-parity` |
| Console 与嵌入资源 | `make verify-console` |
| Rust 传输 | `make verify-transport` |
| 本地部署验收 | `make verify-cutover` |

`test-core` 和 `test-critical` 用于开发时快速反馈，不能替代完整验证。测试选择以 [Makefile](../../Makefile) 为准。各项与 CI 的关系见[持续集成](continuous-integration.md)。

### Go 与双后端

不设 `AI_GATEWAY_LEDGER_TEST_POSTGRES` 时，可切换后端的测试使用 SQLite，依赖该变量的 PostgreSQL 专项跳过。要覆盖 PostgreSQL，先准备可创建、删除临时库的隔离测试实例。只接受 `127.0.0.1` 上的 `postgres` 管理库，禁止指向部署实例。将下面的用户和端口替换为测试实例的值：

```bash
export AI_GATEWAY_LEDGER_TEST_POSTGRES='postgres://test@127.0.0.1:5432/postgres?sslmode=disable'
export OAUTH_TEST_POSTGRES=1
make verify-go
```

设置管理库地址后，`make verify-go` 在普通和 Race 测试后临时取消该变量，用 SQLite 再跑启动、优雅停机和关键转发回归。额外两组不启用 Race。

`OAUTH_TEST_POSTGRES=1` 单独启用 OAuth 临时容器测试。`make verify-parity` 不需要这两个变量，它构建带 Console 的 `bin/ai-gateway`，自行准备 SQLite 文件、PostgreSQL 容器和回环模拟服务。两种容器测试都要求本机 Docker 已有 `postgres:18.4-alpine`。

本地部署验证使用 `make verify-cutover`。将 `GATEWAY_TEST_IMAGE` 指向本地构建的 Gateway 镜像。需要本机 Docker、可用的 systemd 用户管理器、uv 和 Playwright Chromium。此命令只新建临时实例，不会替换已安装的服务。

### Console 与 API 契约

修改 Console API 时，先改 [OpenAPI](../openapi/console-v1.yaml)，再运行：

```bash
pnpm --dir web/console generate:api
make verify-console
make verify-parity
```

生成声明不能手改。浏览器流程、嵌入式资源和 API mock 的选择见[前端指南](../../web/console/README.md)。

### 外部调用与负载

修改转发路径还需[真实上游 smoke](real-upstream-smoke.md)：必须明确授权并使用专用凭据，
它会产生费用。缺少授权或凭据时如实报告阻塞，不能声称完整验证。

[性能 Harness](forwarding-performance.md)只在明确要求性能运行时执行。构建工具或运行
`go test ./e2e/go_parity` 不会启动负载，也不等于做过性能测量。

## 提交与交付

检查 diff，只提交本任务的改动，记录实际运行的命令及结果。本地验证通过并获明确授权后，运行 `git push origin main` 直接推送到 GitHub，无需创建 PR。推送后核对该提交的 [CI 结果](continuous-integration.md)。
如需创建或合并 PR，须获明确授权。[版本发布](releasing.md)须另行授权。
