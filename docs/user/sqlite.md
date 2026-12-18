# SQLite 单实例部署与恢复

> 状态：当前。本地 Go 候选版仅支持 Linux、本地文件系统与协作式单实例。

SQLite 适合 Linux 单机部署。Console、路由、请求日志与结算共用一个由 Gateway 进程独占的数据库。备份和恢复需要停机；需要多实例时使用 PostgreSQL。

## 1. 构建并选择 SQLite

Go 网关已包含 SQLite 驱动。旧版 Rust 网关的 `sqlite-backend` 构建选项不再适用。以下命令构建带 Console 界面的本地候选版：

```bash
pnpm --dir web/console install --frozen-lockfile
make build
install -d -m 0700 ./data/sqlite
```

在普通配置模板中替换整个 `[database]` 段，其他设置见[快速开始](quickstart.md)和[配置指南](production-configuration.md)。全新部署且没有待迁移的 v1 数据库时，使用**新的数据库路径及专用空 spool 根目录**；若已有其他基线的账本，先按[切换指南](upgrades.md)保留原件。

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
- 每个数据库使用专属目录，spool 使用另一个由运行 UID 独占的 `0700` 目录；不要把两者嵌套。
- 候选版共用一条 SQLite 连接。`max_connections` 不会增加读连接。`connect_timeout_seconds` 限制启动时打开数据库和迁移的时间，SQLite busy timeout 固定 5 秒。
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

`docker-compose.sqlite.yaml` 为数据库、request spool、Images 临时目录和可选原始诊断提供独立卷。按[生产部署](production-deployment.md)生成 JWT 密钥，复制 `deploy/compose/config.example.toml` 到 `config/config.sqlite.toml`，修改 Console 的 `allowed_origins`，把数据库段换为：

```toml
[database]
url = "sqlite:///var/lib/ai-gateway/sqlite/gateway.sqlite"
connect_timeout_seconds = 5
```

SQLite 不使用 `password_file`。entrypoint 在降权到 UID/GID 10001 前准备 `0700` 数据库目录；该卷只供一个容器运行。保持 Compose 项目名不变。使用独立的本地镜像名，避免与旧版镜像混淆。仅在使用 Codex 时按[连接器说明](connector-plugins.md)追加只读挂载。

```bash
export AI_GATEWAY_SQLITE_IMAGE=local/ai-gateway:0.15.3-go-candidate.1
docker compose -f docker-compose.sqlite.yaml build gateway
docker compose -f docker-compose.sqlite.yaml run --rm -T --no-deps gateway \
  bootstrap-admin --config /run/ai-gateway/config.toml \
  --email admin@example.com --display-name Admin --password-stdin < /secure/admin-password
docker compose -f docker-compose.sqlite.yaml up -d --no-build --pull never
```

已有文件必须保持 UID/GID 10001；entrypoint 不递归修复恢复数据的错误所有权。

## 停机成对备份

先确定受保护的绝对备份目的地和恢复位置，准备同 UID 且不可由其他用户写入的父目录。目的地不能放进数据库或 spool，也不要散落在源码、配置或临时目录。系统服务可使用部署方批准的 `/var/backups/ai-gateway/<environment>/`，并另保留异机恢复副本。

数据库中有客户端及上游秘密，spool 中有计量和未决记录；备份同样是敏感数据。
维护前停止全部相关 Gateway 进程，禁止复制后并行运行两个账本副本。
使用相同 UID 和当前工作目录执行：

```bash
./bin/ai-gateway backup-sqlite --config /absolute/config.toml \
  --destination /absolute/backups/new-snapshot
./bin/ai-gateway restore-sqlite --source /absolute/backups/new-snapshot \
  --destination /absolute/recovery/new-instance
```

目的目录必须不存在，父目录需预先创建、同 UID、不可被其他用户写入。
备份来源为配置中的数据库和**完整** `request_logging.spool_directory`；
后者的相对路径仍按当前工作目录解析。工具：

1. 独占数据库和 journal，检查数据库身份、完整性与外键，执行 WAL checkpoint。
2. 复制主库、身份文件与 journal 的 `.identity` 和 `.slot` 文件，保留未决请求。
3. 写入版本 2 的 `manifest.json`，记录数据库 UUID、相对路径、大小和 SHA-256。同步文件和目录后发布快照。
4. 恢复时检查清单、文件集合、摘要、数据库和 journal 身份。程序先发布 spool，再发布数据库。命令失败时目标可能不完整，不要启动它，也不要覆盖原件。

恢复后先离线校验。将下例中的 UUID 换成备份清单中的数据库 UUID：

```sh
ai-gateway verify-sqlite-restore new-instance/database/gateway.sqlite "$DATABASE_UUID"
```

校验会独占数据库，核对身份文件、迁移、完整性与外键，并执行 WAL checkpoint。成功时无输出，失败时返回非零退出码。该命令不能代替对配套 spool 和备份摘要的检查。

恢复后配置：

- 数据库 URL 指向 `new-instance/database/gateway.sqlite`；
- spool 指向备份中的完整根目录 `new-instance/spool`；
- 外部配置、JWT 密钥、匹配的 Rust 连接器可执行文件及摘要和代理/网络环境需另行安全保存并配套恢复，不包含在 snapshot 内；
- Images 临时上传目录与 `[diagnostics].directory`（`/var/lib/ai-gateway/diagnostics`）均不属于财务备份，不恢复在途 HTTP 请求或历史诊断记录。

若恢复中断，保留现场，核对目录和进程占用。再次恢复时选择新的空路径。
校验和检测损坏，不证明来自可信操作者；仅恢复受保护、可信来源的快照。

## 升级与未知结果

恢复工具用于与程序匹配的数据库和 spool，不转换存储基线。原版本的账本用原版本程序恢复；本版本可重新打开自身初始化的数据库，并从本基线的成对备份恢复。切换前的排空和备份步骤见[切换指南](upgrades.md)。

Go 在轮换令牌前持久标记凭证。刷新结果不明时，需重新授权或导入正确凭证。手动重置额度的结果不明时，保留审计关联 ID 并向供应商核对，不得自动重试。旧版 `_gateway_codex_operations` 非空时服务拒绝启动，不能靠删除行绕过检查。
详见[Codex 仓储协议](../development/sqlite-codex.md)。

## 恢复后验证

确认新数据库与 spool 均指向恢复树、旧实例已退出、文件所有权正确，核对用户、Key、历史费用与 backlog 后再恢复入口。恢复副本不能与原账本并行承载业务；HTTP 请求和未知 provider 结果不会因文件恢复自动变成可安全重试。
