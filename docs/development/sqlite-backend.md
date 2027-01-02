# SQLite 后端

> 状态：当前。

Linux 版 Go 网关支持 SQLite 单机部署。`database.url` 选择后端；身份、控制面、Codex、计量、查询和管理 CLI 共用同一个数据库。启用方式、目录权限和备份命令见[部署指南](../user/sqlite.md)。

## 连接与事务

[`store.Open`](../../internal/store/store.go) 的主连接池只有一条读写连接，`database.max_connections` 不会增加连接数。主连接使用立即事务、WAL、`synchronous=FULL`、外键和递归触发器。每条连接注册约束函数并关闭可信 schema。不要在持有事务或未关闭结果集时向主连接池申请第二条连接。

[排行榜刷新](../../internal/rankings/refresh.go)每轮在独立的只读连接上扫描一次计量事实，用临时表计算周期总额、排名和变更条目。它复用主库的文件锁和身份检查，只在发布快照时通过主连接开启写事务。每轮的超时预算为 2 分钟，其中等待主连接、写入和 `COMMIT` 共用 1 秒的发布预算。驱动无法中断的磁盘 I/O 可能超出预算。发布回滚时保留上一版快照，每轮结束时关闭只读连接。

PostgreSQL 可用行锁保护同一请求的结算。SQLite 在事务开始时取得写锁，不使用 `FOR UPDATE`。受事务时钟保护的列用 `updated_at=ag_now()` 更新，不用 `CURRENT_TIMESTAMP`。余额和额度以规范十进制文本写入，不从审计 JSON 或浮点数还原。调用供应商前要结束写事务，见[维护操作](sqlite-codex.md)。

## 身份与控制面

服务、首个管理员初始化和密码重置共用文件所有权检查与迁移入口。两个管理员命令只从标准输入读取密码。认证、会话用途、令牌轮换与撤销、邀请和注册码规则与 PostgreSQL 相同，见[认证与授权](console-auth.md)。

管理和自助写入在事务内核对身份、权限、归属和版本。自助签发 Key 或变更授权目标时还要核对 Policy 范围。业务修改与脱敏审计一起提交。读配置时在同一事务加载路由依赖和凭证状态。候选校验、依赖清理和提交后的发布遵循[控制面契约](database-architecture.md#控制面提交与发布)与[软删除规则](soft-deletion.md)。

## 实现入口

| 修改内容 | 入口 |
| --- | --- |
| 目录所有权、文件身份、初始化及重开 | [SQLite 生命周期](sqlite-lifecycle.md) · [`sqlite_linux.go`](../../internal/store/sqlite_linux.go) |
| 类型、金融精度与约束 | [列编码](sqlite-schema-mapping.md) · [有序迁移链](../../migrations/sqlite/0001_baseline.sql)（`migrations/sqlite/`） |
| 双后端共享的操作和事务 | [持久化契约](persistence-contracts.md#接口与实现位置) |
| 金额写入、排序和聚合 | [SQLite 金额精度与查询](sqlite-metering.md) |
| OAuth、额度和外部副作用 | [Codex](sqlite-codex.md) |
| 数据库恢复 | [`backup_linux.go`](../../internal/store/backup_linux.go) · [部署指南](../user/sqlite.md) |

## 验证

```sh
go test ./internal/store ./internal/ledger
go test ./internal/auth ./internal/account ./internal/invitations ./internal/identity ./internal/selfservice
go test ./internal/topologywrite ./internal/network ./internal/routing ./internal/settings
```

控制面改动重点核对并发领取最后一个邀请码、会话撤销、权限和版本冲突、事务回滚与发布失败。用[双后端系统 E2E](system-e2e.md)核对文件独占、进程崩溃和离线恢复。
