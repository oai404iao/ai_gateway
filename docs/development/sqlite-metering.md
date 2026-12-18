# SQLite 耐久计量、结算与查询

> 状态：当前。两种数据库共用 `internal/ledger`，SQLite 按规范十进制文本读写金额。

## 接口与实现地图

| 入口 | 说明 |
| --- | --- |
| [`internal/journal`](../../internal/journal/) | 预分配本地文件、意图、终态和崩溃重放 |
| [`ledger.Persist`](../../internal/ledger/ledger.go) | 计量事实、入口、待结算项及日志投影 |
| [`ledger.Recover`](../../internal/ledger/settle.go) | 恢复数据库待结算项和未完成的日志投影 |
| [`internal/billing`](../../internal/billing/) | 精确定价、倍率和舍入 |
| [`internal/report`](../../internal/report/) 和 [`internal/rankings`](../../internal/rankings/) | 费用、状态与排行 |

## 接收、计量与重放

SQLite 使用一个数据库连接，串行回放。入口事务保存计量事实及待处理项。事实主键是请求 UUID。已有记录必须与本次内容一致，不能因当前渠道已改绑就重算历史价格或归属。重放不依赖查询日志是否还在。完整顺序见[日志耐久化](request-log-durability.md)。

## 唯一结算与恢复

`settle` 只为合格事实认领回执。仅当事务新增了回执，才读取请求时的用户和 Key，验证归属，更新余额和已用额度。两项更新与删除待结算项在同一事务中。任一步失败就回滚，包括余额或额度超出金额列范围。提交响应丢失时，以相同请求 ID 重试，不能单独重做账户更新。

## 查询和精确聚合

金额采用十进制文本。`ledger.adjust` 以精确有理数加减，按列精度检查范围。不要把金额转成 `float64`、按文本顺序排序或用展示日志还原账本。个人费用与额度窗口读请求时的计量事实，渠道状态可读日志投影。零额回执、未知费用和没有请求是三种不同情况。见[统计口径](statistics.md)。

## 验证

```sh
go test -count=1 ./internal/ledger ./internal/report ./internal/rankings ./internal/store
make verify-parity
```

检查同一 UUID 多次交付后只有一张回执、余额只扣一次。另测未知费用、事务失败和重启。隔离 PostgreSQL 的环境变量见[开发环境](getting-started.md)。旧版批处理实现见[历史计量文档](https://github.com/oai404iao/ai_gateway/blob/d6a69b2/docs/development/sqlite-metering.md)。
