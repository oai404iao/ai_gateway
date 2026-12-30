# 计量、结算与故障恢复

> 状态：当前。

[网关](../../internal/relay/prepare.go)为每个逻辑请求生成一个 UUID。换路沿用原 UUID，WebSocket 每条 `response.create` 和客户端重新提交的请求各用新 UUID。唯一回执保证同一 UUID 不会重复扣款，不保证上游只执行一次。设计取舍见[数据库意图与原子结算](../adr/durable-metering.md)。

## 派发前登记意图

选出候选后，[Pipeline.AdmitWithQuota](../../internal/ledger/ledger.go)在事务中核对数据库身份，把请求 UUID、用户、Key、起始时间、操作和客户端模型写入 `request_intents`。限额 Key 还要核对库中的累计已用额度，避免上一次结算确认丢失时仅凭内存值放行。网关不预扣在途费用，并发请求仍可能超限。

额度耗尽时返回 `429 insufficient_quota`。无法确认意图提交时返回 `503 accounting_unavailable`，不派发。部分[未派发的请求](../../internal/relay/rejected.go)也会记录意图和事实，意图本身不能证明上游已收到请求。[定时测试](../../internal/probe/round.go)用 `AdmitProbe` 核对调度条件，按系统身份计费。

## 终态和金额

[最终尝试](../../internal/relay/finish.go)提供请求时的渠道、凭证、上游结果和下游交付结果。凭证 UUID 写入事实的 `upstream_credential_id`，无凭证时为 `NULL`。改绑渠道不能转移历史费用。计量读取[显示变换前的用量](usage-normalization.md)，不因用量缺失或损坏而改写合法响应。

[计价版本 3](../../internal/metering/pricing.go)使用请求计划中的基础价格和规则。按总输入量选择长上下文档位，匹配变换后的请求体、服务档位、请求开始时段和最终候选倍率。有效响应档位优先于请求档位。[计费代码](../../internal/billing/billing.go)将有效 USD 单价按中点取偶保留 12 位小数，再计算总额：

```text
总额 = ((输入量 - 缓存命中量 - 缓存写入量) × 输入价 + 缓存命中量 × 命中价
        + 缓存写入量 × 写入价 + 输出量 × 输出价) / price_unit_tokens
```

版本 3 对缓存写入只收写入单价。版本 2 曾同时计入普通输入价，历史事实和回执保留原版本，不重算。各项不单独舍入，总额按中点取偶保留 8 位小数。单价和金额的存储精度均为 24 位。

非 Token 模式按 `billable_units × flat_unit_price` 计算，不要求 Token 快照完整。按次计 1，按张取[协议返回的图片数](usage-normalization.md#图片与流式结束)，按秒优先取 `duration`、`usage.seconds` 或 `usage.audio_duration_seconds`，未提供有效时长时允许回退到请求耗时。上游秒数支持 JSON 指数形式，先按中点取偶保留 6 位小数，再用同一数值计价和入库。超出可存范围时保留事实，金额未知。

[Event.Meter](../../internal/ledger/event.go)冻结终态和摘要。`calculated_amount` 是网关计算值，不是供应商账单。事实的 `cost_amount` 是策略应扣金额，实际结算看回执。

数据库根据事实生成 `amount_state`：

| 状态 | 结算规则 |
| --- | --- |
| `priced` | 模型和价格证据完整，金额已知。核对 Key 归属后可结算。 |
| `zero_by_policy` | `failed` 或 `cancelled` 按零费用结算，仍可保留观察到的用量和计算值。 |
| `not_applicable` | 未计价的 `rejected` 或无费用的 `web_search`，不生成零额回执。 |
| `unknown` | 其他金额未知的终态，例如成功但缺最终用量或金额溢出。不扣款，不记零。 |
| `invalid` | 有金额但缺少合法结算证据，不得认领回执。 |

## 财务事务与重放

[Pipeline.Persist](../../internal/ledger/ledger.go)在同一数据库事务中执行以下操作：

1. 核对数据库身份，按 UUID 匹配未隔离的意图。写入不可变的 `request_metering_facts`，包含计价版本和终态摘要。
2. 有应扣金额时，[settle](../../internal/ledger/settle.go)只为 `priced` 和 `zero_by_policy` 认领唯一的 `request_settlements` 回执，并核对 Key 归属。只有本事务新增的非零回执才扣减余额并增加 Key 已用额度。
3. 删除意图。对已结算的请求，读取 Key 的累计已用额度。任一步失败都回滚，不能单独重做余额更新。

提交确认后，网关调用 `State.Settled` 同步已结算额度。若提交确认丢失，只用原 UUID 和原冻结事件重试财务事务。

若意图已不存在，只有已存事实的终态摘要与冻结事件一致才视为重复提交。身份不符、同 UUID 不同终态或意图已隔离时，保留原证据，不覆盖或按当前配置重算。事实和回执均不可更新或删除。清理查询日志不会改变扣款权。

## 日志与查询

[转发器](../../internal/relay/rejected.go)调用 `Pipeline.Finish` 后，在事务外尝试将日志副本放入队列。财务提交仍待重试时，日志也可能已经可见。反之，扣款成功后日志可能永久缺失。财务重试不补写日志。

[日志队列](../../internal/requestlog/writer.go)最多容纳 256 条，满时丢弃新日志。后台写入者每条只尝试一次，超时 500 毫秒。连续失败后短暂退避并限制告警频率。关机可能丢失内存队列。SQLite 的日志写入与结算仍会竞争同一连接。

个人用量、花费和排行读计量事实，渠道延迟和成功率读请求日志。Console 的 `billed_at` 来自回执的 `settled_at`。统计中 `cost_amount IS NOT NULL` 不代表已结算。详见[统计口径](statistics.md)。

## 故障恢复

按请求 UUID 核对告警、意图、事实、回执和上游证据。不要用日志副本补扣或重发上游请求。网关没有自动补账或冲正接口。

| 信号 | 处理 |
| --- | --- |
| `accounting_admission_commit_unknown` | 意图提交结果未知，当前进程暂停新财务准入。核对数据库中的意图，不能把超时当作回滚。 |
| `accounting_amount_unknown` | 核对最终用量和价格。已记录终态并不代表费用已知。 |
| `accounting_pending` | 暂停新财务准入。[重试队列](../../internal/ledger/pipeline.go)只在内存保留原 UUID 和冻结事件，按 1、2、5、10、30 秒间隔重试财务写入。最多 256 条，耗尽次数或容量后保持停发，需人工核对。 |
| `accounting_reconciliation_required` | 永久错误时尝试在原意图保存 `failed_terminal`，标记 `reconcile`，不覆盖已有证据。成功隔离的单笔错误不阻塞其他请求。若数据库身份改变或检测到损坏，网关停止准入，先核对备份，不重建身份标记。 |

进程在财务提交前退出可能丢失用量和内存中的重试事件。[启动时](../../cmd/gateway/startup.go)先取得数据库独占权，再由 `Pipeline.Start` 把未标记且没有终态的遗留意图标为 `orphaned`，有失败终态的标为 `reconcile`。两类都需人工核对。没有可信终态时不猜量、不扣款、不记零。

```sql
SELECT id, started_at, failure_code FROM request_intents ORDER BY started_at;
SELECT id, amount_state FROM request_metering_facts WHERE amount_state IN ('unknown','invalid');
```

备份和回退见[升级与恢复](../user/upgrades.md)。还原后核对恢复点以后的上游调用，不能从查询日志恢复账本。

## 验证

运行 `go test ./internal/ledger ./internal/report ./internal/rankings` 验证计量和查询。按[持久化契约](persistence-contracts.md)核对双库的重放、冲突、金额精度和回执。
