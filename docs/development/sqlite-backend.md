# SQLite 后端

> 状态：当前。

Linux 版 Go 网关 支持单实例本地部署。`database.url` 选择后端；身份、控制面、Codex、计量、查询和管理 CLI 共用同一个数据库。启用方式、目录权限和备份命令见[部署指南](../user/sqlite.md)。

## 连接与事务

Go 通过 `database/sql` 打开一个 SQLite 连接，读写共享它。`database.max_connections` 不会增加 SQLite 连接数。驱动使用立即事务、WAL、`synchronous=FULL`、外键和递归触发器。每条连接注册约束函数并关闭可信 schema。不要在持有事务或未关闭结果集时向连接池申请第二条连接。

路由变更在提交后发布快照。OAuth 刷新不跨网络调用持有写事务，见[维护操作](sqlite-codex.md)。

## 实现入口

| 修改内容 | 入口 |
| --- | --- |
| 目录所有权、文件身份、初始化及重开 | [SQLite 生命周期](sqlite-lifecycle.md) · [`sqlite_linux.go`](../../internal/store/sqlite_linux.go) |
| 类型、金融精度与约束 | [列编码](sqlite-schema-mapping.md) · [有序迁移链](../../migrations/sqlite/0001_baseline.sql)（`migrations/sqlite/`） |
| 会话、认证与控制面发布 | [控制面](sqlite-control-plane.md) |
| 事实、幂等结算与精确查询 | [计量](sqlite-metering.md) |
| OAuth、额度和外部副作用 | [Codex](sqlite-codex.md) |
| 数据库与 spool 成对恢复 | [`backup_linux.go`](../../internal/store/backup_linux.go) · [部署指南](../user/sqlite.md) |

修改后运行 `go test ./internal/store ./internal/ledger` 和[双后端系统 E2E](system-e2e.md)。真实文件和子进程覆盖连接所有权、崩溃重放、离线恢复；对照 PostgreSQL 验证相同输入产生相同业务结果。
