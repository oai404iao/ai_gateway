# 数据库升级与恢复

> 状态：当前。

## 新建数据库

新部署使用[全新 PostgreSQL 卷](production-deployment.md)或[新的 SQLite 路径](sqlite.md)。网关在空库中建立对应后端的 Go 基线，按顺序执行后续迁移，写入完整的[默认转发策略](production-configuration.md)。

只有当前 Go 基线的库支持增量升级。遇到不兼容的非空库，网关拒绝启动，不覆盖数据或改写迁移历史。先核对连接目标、数据库身份和迁移校验和。不要清空卷、删除迁移记录或重建身份文件。版本号相同不代表基线相同。

请求日志的客户端和会话字段直接写入首发前的 `0001_baseline.sql`。用此前基线初始化的 PostgreSQL 和 SQLite 库都不能直接换用新二进制，启动时会因迁移校验和不匹配而失败。没有自动升级或回填步骤。

## 备份会话绑定

PostgreSQL 和 SQLite 的首版建库脚本都包含 `session_channel_bindings`。没有从旧基线升级或按历史日志回填绑定的步骤。备份和恢复时，将该表与 Key、逻辑渠道保留在同一停写点。遗漏绑定或回退到更早的备份可能让已锁会话改投其他渠道。

每个已确认的 Key 和真实会话组合占一行。每次确认都写库，行数随新会话增加，没有 TTL、后台清理或管理员解锁接口。Key 停用或过期、渠道软删除、重载配置和清理亲和缓存都不删绑定。只有物理删除 Key 才级联删除其绑定。不要直接删行腾空间。

评估容量时，按 Key 统计行数和最近确认时间的范围即可，不需要导出会话摘要。`updated_at` 不是到期时间。

```sql
SELECT api_key_id, COUNT(*) AS bindings, MIN(updated_at), MAX(updated_at)
FROM session_channel_bindings
GROUP BY api_key_id;
```

## 升级前检查传输方式

从接入配置 Go/Rust 的版本升级时，先在旧库执行以下只读查询。它也检查已停用但未删除的渠道和接入。

```sql
SELECT c.credential_id, COUNT(*) AS channels
FROM upstream_channels c
JOIN upstream_accesses a ON a.id = c.access_id
WHERE c.deleted_at IS NULL AND a.deleted_at IS NULL
GROUP BY c.credential_id
HAVING COUNT(DISTINCT a.transport_kind) > 1;
```

有结果时，迁移会报 `mixed Go/Rust transports`，不会替你选一种。对每个列出的凭证，在旧版 Console 统一引用它的接入的传输方式，或将需要不同传输的渠道改绑不同凭证。`credential_id` 为空的一行代表所有无凭证渠道，它们必须统一。仅停用渠道不能消除冲突。先在旧版处理完，再备份和升级。

迁移保留已有渠道的转发方式。存在无凭证渠道时，它们的传输方式成为系统默认值；否则沿用原 `upstream.maintenance_transport`。已绑定的凭证按原转发方式配置，未绑定的凭证沿用原维护方式。与新默认值相同的凭证设为「系统默认」，其余明确指定 Go 或 Rust。未完成的 OAuth 授权使用新默认值。

升级后不再单独配置维护传输。原来转发与维护不同的账号，维护请求也会改用转发方式。先检查 [Rust 套接字](connector-plugins.md#可选的-rust-传输)是否可用。自动化脚本请把系统设置字段换成 `upstream.default_transport`，在凭证而非接入上设置 `transport_kind`。

## Go 基线的增量升级

1. 先在隔离副本演练升级和恢复。核对[实例预算与请求上限](production-configuration.md#升级前核对单次上限)、[图片暂存空间](production-configuration.md#图片临时目录)和完整策略。新增必填项由对应增量补齐，启动和保存无关分节不会补值。
2. 暂停入口、管理写入和定时测试，等待在途请求与财务重试结束。重试队列只在内存中。核对 `request_intents`、计量事实、回执、余额和 Key 已用额度。没有可信终态的意图保留 UUID 和证据，不补扣、不记零、不重发上游请求。查询日志不能证明结算结果。
3. 停止网关、维护任务和自动重启。保存同一停写点的数据库、程序、配置、密钥和可选传输服务。PostgreSQL 做一致备份，另存角色和扩展信息，在隔离库恢复并核对身份。SQLite 用升级前版本做[停机备份和恢复校验](sqlite.md#停机备份)。
4. 只启动一个新实例。PostgreSQL 为[运行锁](production-configuration.md#连接与日志容量)另留一个连接。锁不能替代停旧进程。程序核对数据库身份、基线结构和已应用的完整迁移前缀，再按顺序执行后续脚本。拒绝启动时保留原件，先核对错误和备份，不改履历。
5. 核对迁移结果、账户、授权、路由和[意图恢复](../development/independent-metering.md#故障恢复)。确认未决项有据可查、财务准入和配置发布正常，再恢复入口。`/health` 只说明进程可响应。增量升级保留已有策略、余额、Key 已用额度、计量事实和结算回执。

## 从备份恢复

如果升级后还没有业务写入或不可逆的外部操作，先停止新进程，再用升级前的程序和同一停写点的整套备份恢复。不要让旧程序直接打开已执行增量迁移的库。

即使没有开放流量，网关也可能已经轮换令牌。发生上游调用、令牌轮换、额度重置、账户或配置修改后，先停写，按请求 UUID、凭证身份和变更记录对账。直接恢复备份可能丢失扣款记录或恢复已失效的令牌。
