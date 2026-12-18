# 请求日志耐久化流水线

> 状态：当前。Go 只回放自己的日志格式，不读取旧 Rust spool。

每个获准派发的逻辑请求都有一个 UUID。HTTP 重试共用该 UUID，WS 的每条 `response.create` 单独计量。[网关](../../internal/relay/service.go) 持有请求时的价格和身份，[日志目录](../../internal/journal/) 保存数据库提交前的恢复证据，[账本](../../internal/ledger/) 负责唯一结算和日志投影。

## 请求准入与本地同步

`Journal.Admit` 先检查容量、目录故障和重复 UUID。它为 `<id>.slot` 预分配空间，写入意图并同步文件及目录。当前意图上限 16 KiB，终态上限 1 MiB，两段各有 12 字节头。预算按预留空间计算，不按实际 JSON 长度计算。未能持久预留时返回 `503 request_log_unavailable`，不向上游发送请求。

`Journal.Finish` 在同一文件的固定偏移写入终态并同步。帧校验覆盖请求 ID 和内容。内存通知只唤醒回放器，不承载唯一副本。收到上游响应与本地同步不是原子操作，因此不能仅凭客户端收到响应就宣称账本已更新。

## 故障恢复与未知 usage

| 情况 | 处置 |
| --- | --- |
| 只有意图或终态无法确认 | 保留证据，按 `request_log_reconciliation_required` 中的 UUID 核对。不自动重发，不推断费用为零。 |
| 可读的完整终态 | 使用原 UUID 和请求时的归属、用量及价格重放。 |
| 数据库错误或不可变事实冲突 | 保留文件。恢复连接或查明差异后重试，不覆盖原事实。 |
| 仅容量不足 | 不删除未决文件。等待已完成记录排空，或增加可用磁盘。 |
| 写入或同步故障锁定 | 暂停派发，保存原目录，检查存储，排除故障后从原目录重启。 |

有意图不代表已派发。成功终态缺少可信计数也不等于实际用量为零。人工核对时同时检查事实、账户归属、回执、日志投影和提供方证据。没有证据时继续保留待核对状态。

### 目录与数据库必须配对

每个进程独占 `request_logging.spool_directory`。目录只容纳 `.identity` 和请求文件。程序持有目录锁，启动时检查文件所有权和数据库身份。PostgreSQL 使用[迁移 0007](../../migrations/0007_journal_database_identity.sql) 的 UUID，SQLite 使用 `_gateway_sqlite_identity`。有积压却无身份标记的目录不能事后绑定。不要手工改标记、混合目录或删除文件绕过检查。

## 数据库接收、计量与投影

1. `ledger.Persist` 校验并规范化终态。事务内写入新计量事实、已计量的 `request_log_ingest` 和合格的 `request_settlement_pending`。旧 UUID 必须通过等价性检查。
2. `settle` 在独立事务内认领唯一回执，更新余额与 Key 已用额度，删除待结算项。未新增回执就不再扣款。
3. `project` 写入 `request_logs`，并删除匹配的已计量入口记录。结算不以投影可见为条件。
4. 网关读取最新额度，回放回调成功后才删除对应文件并同步目录。删除前崩溃会重复投递，不会重复扣款。

启动时 `ledger.Recover` 先恢复数据库中的待结算项与未完成投影，然后再回放本地文件。详见[独立计量](independent-metering.md)。

## journal 与升级边界

当前 Go 数据库入口的 `schema_version` 为 `12`。它不是旧版 spool 的转换器。迁移前必须用原程序排空旧版日志和数据库入口，保留同一停写点的成对备份，另给 Go 分配空目录。[升级指南](../user/upgrades.md)区分已有 v1 账本和更早的存储基线。

## 关闭与容量

`request_logging.spool_max_bytes` 限制目录预算，`spool_min_free_bytes` 保留文件系统余量。PostgreSQL 回放最多使用 8 个工作协程，SQLite 串行。停机时网关停止接入、关闭会话，再按 `shutdown_drain_seconds` 排空。超时不代表记录已结清，必须保留对应数据库和日志目录。

## 验证入口

```sh
go test -count=1 ./internal/journal ./internal/ledger ./internal/store
make verify-parity
```

进程强杀能验证重启路径，不能证明磁盘断电或主机永久丢失时不丢数据。旧的追加日志、检查点与容量试验见[原设计记录](https://github.com/oai404iao/ai_gateway/blob/d6a69b2/docs/development/request-log-durability.md)。
