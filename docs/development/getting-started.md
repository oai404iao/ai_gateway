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

修改前创建独立 worktree，不直接在主 checkout 的 `main` 开发。已有用户改动不得重置或覆盖。
下面源码相关命令在任务 worktree 根目录运行。

## 准备本地配置与数据库

在全新的配置目录执行；已有文件时先检查，不要重新生成并覆盖密码或 JWT 密钥：

```bash
umask 077
mkdir -p ./config ./data/go-request-log
openssl rand -hex 32 > ./config/postgres-password
chmod 600 ./config/postgres-password
cp config.example.toml ./config/config.toml
docker compose up -d
```

默认读取 `./config/config.toml`，相对路径以工作目录为准。不要提交密码和运行配置。内置 `general` 不需要连接器。Codex 只需要[预编译的配套程序](../user/connector-plugins.md)。

测试旧版数据时使用隔离副本。先用旧版排空日志，再换新的 Go 日志目录。详见[迁移手册](go-gateway-migration.md)。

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
| `internal/connector/` | 外部子进程的校验、启动和本地协议 |
| `internal/store/`、`migrations/` | 数据库生命周期和历史 SQL |
| `internal/journal/`、`internal/ledger/`、`internal/billing/` | 持久意图、计量、结算和定价 |
| `internal/console/`、`web/console/` | 管理接口注册和 React 界面 |
| `e2e/go_parity/` | 历史契约、隔离双库和旧版交接测试 |

## 选择验证层级

以下是常用入口；涉及多个区域时合并对应检查，完整要求见 [`AGENTS.md`](../../AGENTS.md)。

### 文档

```bash
git diff --check
python3 scripts/check-docs.py
```

### Go 与双后端

```bash
pnpm --dir web/console install --frozen-lockfile
make check-fast
make verify-go
make verify-parity
```

`make verify-parity` 先构建带 Console 的 `bin/ai-gateway`。测试只连接回环模拟服务，要求本机 Docker 已有 `postgres:18.4-alpine`。要演练停机交接，在命令前指定 `GATEWAY_HANDOFF_FROM`，值为支持 SQLite 的旧版 Gateway 绝对路径。旧版创建临时库并转发第一笔请求，Go 使用新的日志目录接管，再处理第二笔并重启对账。

设置 `GATEWAY_TEST_CONNECTOR` 为受信任的本机连接器绝对路径后，`go test -race ./internal/connector ./internal/relay ./internal/pluginadmin` 会运行跨进程测试。未指定时跳过真实子进程用例。`OAUTH_TEST_POSTGRES=1` 打开 OAuth 临时容器测试。`AI_GATEWAY_LEDGER_TEST_POSTGRES` 只接受可创建临时库的回环测试地址，如 `postgres://test@127.0.0.1:5432/postgres?sslmode=disable`。禁止指向部署实例。

完整本地交接使用 `make verify-cutover`。先设置 `GATEWAY_HANDOFF_FROM` 和 `GATEWAY_TEST_CONNECTOR`，再将 `GATEWAY_TEST_IMAGE` 指向本地构建的 Gateway 镜像。需要本机 Docker、可用的 systemd 用户管理器、uv 和 Playwright Chromium。此命令只新建临时实例，不会替换已安装的服务。

### Console 与 API 契约

```bash
pnpm --dir web/console install --frozen-lockfile
pnpm --dir web/console typecheck
pnpm --dir web/console lint
pnpm --dir web/console test
pnpm --dir web/console build
```

修改 Console API 时，先改 [OpenAPI](../openapi/console-v1.yaml)，再运行：

```bash
pnpm --dir web/console generate:api
pnpm --dir web/console generate:api:check
go test ./internal/console ./e2e/go_parity
```

生成声明不能手改。浏览器流程、嵌入式资源和 API mock 的选择见[前端指南](../../web/console/README.md)。

### 外部调用与负载

修改转发路径还需[真实上游 smoke](real-upstream-smoke.md)：必须明确授权并使用专用凭据，
它会产生费用。缺少授权或凭据时如实报告阻塞，不能声称完整验证。

[性能 Harness](forwarding-performance.md)只在明确要求性能运行时执行。构建工具或运行
`go test ./e2e/go_parity` 不会启动负载，也不等于做过性能测量。

## 提交与交付

检查 diff、只包含本任务文件，记录实际运行的命令及结果。推送、创建 PR、合并和发布须经明确授权。
发布另见[版本发布](releasing.md)，不要把一般开发验证当成发行门禁。
