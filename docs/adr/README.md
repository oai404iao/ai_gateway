# 架构决策记录

> 状态：当前索引。

| 决策 | 约束与取舍 | 当前实现 |
| --- | --- | --- |
| [数据库意图与原子结算](durable-metering.md) | 上游调用不可撤销，日志丢失不能影响结算。缺失终态时保留意图供人工核对 | [计量、结算与故障恢复](../development/independent-metering.md) |
| [新账本使用独立基线](fresh-ledger-baseline.md) | 拒绝不兼容的迁移历史，避免漏账、重复扣款或改变凭证归属 | [数据库初始化](../development/database-architecture.md#迁移与升级)、[升级与恢复](../user/upgrades.md) |
