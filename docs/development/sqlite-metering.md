# SQLite 金额精度与查询

> 状态：当前。

两种数据库共用[计量与结算规则](independent-metering.md)。SQLite 在金额运算、排序和百分位查询上与 PostgreSQL 不同。

## 金额写入

SQLite 用[规范十进制文本](sqlite-schema-mapping.md#列编码)存储金额。PostgreSQL 可以直接在 `UPDATE` 中对 `numeric` 列加减。[SQLite 结算](../../internal/ledger/settle.go)在同一写事务内读取旧余额和已用额度，用 [adjust](../../internal/ledger/event.go) 以 `big.Rat` 加减，按 8 位小数校验范围后写回。任一金额越界都回滚整个事务。

## 聚合与排序

- [花费报表](../../internal/report/cost.go)读取十进制文本，用 `big.Rat` 累加。不要用 SQLite 浮点 `SUM` 汇总金额。
- [排行聚合](../../internal/rankings/sum.go)在连接上注册 `ag_spend_sum` 和 `ag_token_sum`。前者用精确有理数累计费用，后者对 Token 总数做饱和加法。[排行排序](../../internal/rankings/refresh.go)用 `COLLATE ag_decimal` 比较金额，避免按字典序把 `10` 当成小于 `2`。
- 渠道状态只对有效样本计算延迟和吞吐百分位。[SQLite 查询](../../internal/report/status_sqlite.sql)按值排序，从位置 0 开始，在 `(样本数 - 1) × 分位数` 两侧的相邻样本之间线性插值，对应 [PostgreSQL 的 percentile_cont](../../internal/report/status_postgres.sql)。样本范围见[统计口径](statistics.md#渠道组状态监控)。
