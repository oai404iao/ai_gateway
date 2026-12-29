# SQLite 单实例部署与恢复

> 状态：当前。仅支持 Linux、本地文件系统与协作式单实例。

SQLite 适合 Linux 单机部署。Console、路由、请求日志与结算共用一个由 Gateway 进程独占的数据库。备份和恢复需要停机。SQLite 和 PostgreSQL 都只允许一个 Gateway 实例使用同一数据库。

## 1. 准备程序并选择 SQLite

Go 网关已包含 SQLite 驱动。Linux 归档用户在解压目录运行 `./bin/ai-gateway --version`，跳过构建。只有源码用户需要在仓库根目录构建带 Console 的程序：

```bash
pnpm --dir web/console install --frozen-lockfile
make build
```

在对应根目录创建私有数据目录：

```bash
install -d -m 0700 ./data/sqlite
```

在普通配置模板中替换整个 `[database]` 段，其他设置见[快速开始](quickstart.md)和[配置指南](production-configuration.md)。全新部署使用新的数据库路径。

```toml
[database]
url = "sqlite:///absolute/private/data/sqlite/gateway.sqlite"
connect_timeout_seconds = 5
```

## 2. 核对文件、权限与连接预算

- 路径必须绝对、无符号链接别名；URL 不接受 host、query、fragment、内存库或 `..`。
  不支持 SQLite `password_file`；不能把 PG 密码配置带到此段。
- 数据库父目录必须属于运行 UID，模式恰为 `0700`；主文件、身份 marker、WAL/SHM
  必须是同 UID、单硬链接的 `0600` 普通文件。已有权限错误不会自动修复。
- 每个数据库使用专属目录。
- 图片暂存应使用另一个受限的本地磁盘卷。若与 SQLite 共用文件系统，按[图片临时目录](production-configuration.md#图片临时目录)核对配置的预留空间，默认 5 GiB，另计 WAL、提交和恢复空间。卷名不同不代表磁盘隔离。
- 网关共用一条 SQLite 连接。`max_connections` 不会增加读连接。`connect_timeout_seconds` 限制启动时打开数据库和迁移的时间，SQLite busy timeout 固定 5 秒。
- 仅接受本地 ext 系列、XFS、Btrfs、overlay 和测试 tmpfs。生产不可使用 tmpfs；
  overlay 下层同样必须是本地持久存储。NFS/SMB、多实例共享或绕过应用直接写库不受支持。

## 3. 创建管理员并启动

先按[快速开始](quickstart.md#1-准备数据库与-console-密钥)准备 Console 密钥与 TOML，但不要启动其 PostgreSQL stack，也不要保留 PostgreSQL 密码配置。首次初始化和紧急密码重置均为 stdin-only：

```bash
./bin/ai-gateway bootstrap-admin --config ./config/config.toml \
  --email admin@example.com --display-name Admin --password-stdin < /secure/admin-password
./bin/ai-gateway serve --config ./config/config.toml
```

管理员 CLI、迁移、备份与 serve 使用相同文件/进程所有权。
**运行中的 SQLite 实例不能同时执行管理员 CLI**，需先停机；Console 在线管理不受此限制。

## 使用容器

`docker-compose.sqlite.yaml` 为数据库、Images 临时目录和可选原始诊断提供独立卷。按[生产部署](production-deployment.md)生成 JWT 密钥，复制 `deploy/compose/config.example.toml` 到 `config/config.sqlite.toml`，修改 Console 的 `allowed_origins`，把数据库段换为：

```toml
[database]
url = "sqlite:///var/lib/ai-gateway/sqlite/gateway.sqlite"
connect_timeout_seconds = 5
```

SQLite 不使用 `password_file`。entrypoint 在降权到 UID/GID 10001 前准备 `0700` 数据库目录；该卷只供一个容器运行。保持 Compose 项目名不变。只有选择 [Rust 传输](connector-plugins.md)时才需要挂载套接字目录。

默认镜像名指向正式发行版（自 `v0.16.0` 起为 Go 网关；早期的 `v0.15.3` 对应旧 Rust 网关）。按交付方式准备镜像，后续命令在同一终端执行。

源码候选版：先覆盖整个镜像名，再从源码构建。

```bash
export AI_GATEWAY_SQLITE_IMAGE=local/ai-gateway:go-candidate.1
docker compose -f docker-compose.sqlite.yaml build gateway
```

Linux 归档：包内 Compose 只使用预构建镜像。已有配套的本地 Go 镜像时，用 `export AI_GATEWAY_SQLITE_IMAGE=local/ai-gateway:go-candidate.1` 指定实际镜像名和标签，跳过构建和拉取。仅在对应 Go 镜像正式发布后，才可用默认值执行 `docker compose -f docker-compose.sqlite.yaml pull gateway`。

确认镜像已在本机，再创建管理员并启动：

```bash
docker compose -f docker-compose.sqlite.yaml run --rm -T --no-deps --pull never gateway \
  bootstrap-admin --config /run/ai-gateway/config.toml \
  --email admin@example.com --display-name Admin --password-stdin < /secure/admin-password
docker compose -f docker-compose.sqlite.yaml up -d --no-build --pull never
```

已有文件必须保持 UID/GID 10001；entrypoint 不递归修复恢复数据的错误所有权。

## 停机备份

先确定受保护的绝对备份目的地和恢复位置，准备同 UID 且不可由其他用户写入的父目录。目的地不能放进数据库，也不要散落在源码、配置或临时目录。系统服务可使用部署方批准的 `/var/backups/ai-gateway/<environment>/`，并另保留异机恢复副本。

数据库中有客户端及上游秘密、计量和未决记录；备份同样是敏感数据。
维护前停止全部相关 Gateway 进程，禁止复制后并行运行两个账本副本。
使用相同 UID 和当前工作目录执行：

```bash
./bin/ai-gateway backup-sqlite --config /absolute/config.toml \
  --destination /absolute/backups/new-snapshot
./bin/ai-gateway restore-sqlite --source /absolute/backups/new-snapshot \
  --destination /absolute/recovery/new-instance
```

目的目录必须不存在，父目录需预先创建、同 UID、不可被其他用户写入。
工具独占数据库，检查身份、完整性和外键，执行 WAL checkpoint。版本 3 的快照包含主库、数据库身份文件和 `manifest.json`，库中保留意图、事实和回执，不包含内存日志队列。恢复会核对文件集合、SHA-256 和数据库身份。旧版快照需用原版本恢复。

恢复后先离线校验。用 `jq` 从备份清单读取数据库 UUID：

```sh
DATABASE_UUID=$(jq -er '.database_id' /absolute/backups/new-snapshot/manifest.json)
./bin/ai-gateway verify-sqlite-restore \
  /absolute/recovery/new-instance/database/gateway.sqlite \
  "$DATABASE_UUID"
```

校验会独占数据库，核对身份文件、迁移、完整性与外键，并执行 WAL checkpoint。成功时无输出，失败时返回非零退出码。该命令不能代替对备份摘要的检查。

恢复后配置：

- 在 TOML 的 `[database]` 段设置 `url = "sqlite:///absolute/recovery/new-instance/database/gateway.sqlite"`；
- 外部配置、JWT 密钥、可选 Rust 传输程序和代理/网络环境需另行安全保存并配套恢复，不包含在 snapshot 内；
- Images 临时上传目录与 `[diagnostics].directory`（`/var/lib/ai-gateway/diagnostics`）均不属于财务备份，不恢复在途 HTTP 请求或历史诊断记录。

若恢复中断，保留现场，核对目录和进程占用。再次恢复时选择新的空路径。
校验和检测损坏，不证明来自可信操作者；仅恢复受保护、可信来源的快照。

## 升级与未知结果

备份、恢复和校验要求数据库履历与程序完整匹配，不执行待应用的增量。先用原版本备份并演练恢复。仅当前 Go 基线的库可由后续版本按序升级，详见[升级指南](upgrades.md)。快照版本号不能代替基线校验。

Go 在轮换令牌前持久标记凭证。刷新结果不明时，需重新授权或导入正确凭证。手动重置额度的结果不明时，保留审计关联 ID 并向供应商核对，不得自动重试。
详见[Codex 仓储协议](../development/sqlite-codex.md)。

## 恢复后验证

确认新数据库指向恢复树、旧实例已退出、文件所有权正确，核对用户、Key、历史费用与 backlog 后再恢复入口。恢复副本不能与原账本并行承载业务；HTTP 请求和未知 provider 结果不会因文件恢复自动变成可安全重试。
