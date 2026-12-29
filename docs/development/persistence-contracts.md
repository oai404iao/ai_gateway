# 持久化契约与实现入口

> 状态：当前。

各业务包通过 `database/sql` 读写。两种后端对相同业务输入应产生相同的账户结果，不要求使用相同的 SQL、锁或错误码。表结构分别由 [PostgreSQL](../../migrations/0001_baseline.sql)（`migrations/`）和 [SQLite](../../migrations/sqlite/0001_baseline.sql)（`migrations/sqlite/`）的有序前向迁移链定义。

## 接口与实现位置

| 操作 | 入口 |
| --- | --- |
| 打开数据库、验证迁移前缀和校验和 | [`store.Open`](../../internal/store/store.go) |
| SQLite 文件所有权、连接函数、备份与恢复 | [`internal/store`](../../internal/store/) |
| 认证、邀请、本人账号和管理员写入 | `internal/auth`、`internal/invitations`、`internal/account`、`internal/identity` |
| 拓扑、凭证、代理与模板 | `internal/topologywrite`、`internal/credentialwrite`、`internal/network` |
| 路由校验与发布 | [`routing.Validate`](../../internal/routing/load.go) 和 [`Runtime.Reload`](../../internal/routing/publication.go) |
| OAuth 刷新与额度重置 | [`internal/oauth`](../../internal/oauth/)、[`internal/quota`](../../internal/quota/) |
| 计量、结算和财务重试 | [`internal/ledger`](../../internal/ledger/) |
| 可丢失的请求日志 | [`internal/requestlog`](../../internal/requestlog/) |
| 报表和排行 | `internal/report`、`internal/rankings` |

## 控制面与外部调用

在同一事务中核对操作者、资源归属与版本，更新业务数据并记录脱敏审计。路由变更在提交前验证完整候选，提交后重新读取并发布。数据库提交和内存发布不是同一事务。敏感变更未发布时，即使旧快照仍在内存中，也不能用于新派发。状态判断见[控制面提交与发布](database-architecture.md#控制面提交与发布)。

调用供应商时不持有写事务。令牌轮换和额度重置超时不代表操作未执行。按[凭证维护](codex-oauth-connector.md#凭证快照与维护)核对结果，不能直接重发。排障日志只保留必要的请求 ID 和错误类别，不写入数据库 URL、令牌、原始正文或供应商响应。

## 金额与归属

| 情形 | 必须保持的结果 |
| --- | --- |
| 单价和费用 | 按请求计划中的价格规则和最终候选倍率计费。有效单价取 12 位小数；各项求和并除以计价单位后，费用取 8 位。均为中点取偶，不能先把分项费用取整。 |
| 余额与 Key 软额度 | 余额可以透支，已用额度不能为负。账户更新溢出时整笔回滚。修改 Key 额度上限不清零已用额度。 |
| 金额未知或不适用 | 成功但无可信费用、未计价的拒绝，不能当作已结算零费用。明确失败/取消的请求按零费用策略处理，仍可保留观察到的 usage。 |
| 凭证归属 | `request_metering_facts.upstream_credential_id` 记录请求时的凭证；NULL 表示无凭证。重放比较包含该列，不按渠道现绑定、当前价格或展示表推算。 |
| 身份与管理 | 定时探测按系统身份、实际价格入账。管理员设余额、邀请码的初始余额属于控制面事务，不生成请求扣款回执。Codex 窗口重置也不是普通账户退款。 |

## 提交与恢复

派发前提交 `request_intents`，限额 Key 在同一事务核对已用额度。可信终态的事实、合格回执、非零账户变更和意图删除必须原子提交。应用层校验不能代替数据库的回执资格与金额约束。日志投影不参与财务事务。

同一 UUID 只允许重放完全相同的冻结终态。不能重扣、补写日志或覆盖冲突证据。仅有意图时不能推断费用。详见[计量、结算与故障恢复](independent-metering.md)和[统计口径](statistics.md)。

新库直接初始化。已有库在执行增量和恢复意图或额度重置前，必须通过身份、迁移前缀和基线结构检查。遇到未知非空库、迁移记录缺失或校验和不符时拒绝打开，不改写原记录。SQLite 拒绝时不能把待处理的 WAL 写回主文件。增量升级和恢复步骤见[升级指南](../user/upgrades.md)。

## 修改后如何验证

从仓库根目录运行；PG helper 需能创建随机测试库的管理连接，不指向业务库：

```bash
go test ./internal/billing ./internal/store ./internal/ledger ./internal/routing ./internal/oauth
make verify-parity
```

[账本测试](../../internal/ledger/ledger_linux_test.go)覆盖请求重放、冲突和结算。[SQLite 对照](sqlite-metering.md)说明精确金额和查询边界。[系统测试](system-e2e.md)使用隔离进程。账户幂等不证明上游恰好执行一次。
