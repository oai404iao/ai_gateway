# 持久化操作接口

> 状态：当前。Go 各业务包通过 `database/sql` 读写。PostgreSQL 和 SQLite 共用业务约束，不强制使用同一条 SQL。

## 接口与实现位置

| 操作 | 入口 |
| --- | --- |
| 打开数据库、验证迁移前缀和校验和 | [`store.Open`](../../internal/store/store.go) |
| SQLite 文件所有权、连接函数、备份与恢复 | [`internal/store`](../../internal/store/) |
| 认证、邀请、本人账号和管理员写入 | `internal/auth`、`internal/invitations`、`internal/account`、`internal/adminwrite` |
| 拓扑、凭证、代理与模板 | `internal/topologywrite`、`internal/credentialwrite`、`internal/network` |
| 路由校验与发布 | [`routing.Validate` 和 `Runtime.Publish`](../../internal/routing/snapshot.go) |
| 本地准入、终态写入与重放 | [`internal/journal`](../../internal/journal/) |
| 计量、结算、日志投影和恢复 | [`internal/ledger`](../../internal/ledger/) |
| 报表和排行 | `internal/report`、`internal/rankings` |

## 控制面事务与发布

在同一事务中检查操作者、资源归属和版本，更新数据并记录脱敏审计。路由变更提交前用事务内候选验证依赖。提交后重新读取并发布快照。`Runtime.Publish` 失败时清空旧授权，防止已撤销的 Key 继续生效。例行 `Runtime.Reload` 读库失败时保留上一份快照。数据库提交和内存发布不是同一事务。

## Codex 外部副作用

`internal/oauth` 将凭证操作与数据库事务分开。子进程调用供应商时，网关不占用 SQLite 写事务。刷新先落库标记不确定状态，再按凭证和 generation 保存结果。收到超时并不能证明服务端没有轮换令牌。配额重置也不能根据客户端超时自行重发。详见[凭证维护](sqlite-codex.md)。

## 事件、错误与观测

调用方必须区分可重放的完整终态、仅有意图的未知请求和不可变事实冲突。错误日志只保留排障所需的请求 ID 和错误类别，不应包含数据库 URL、令牌、原始请求体或供应商响应。

## 验证与限制

```sh
go test ./internal/store ./internal/routing ./internal/ledger ./internal/oauth
```

双库接管与真实进程验证见[系统测试](system-e2e.md)。金额和归属见[行为契约](persistence-contracts.md)。历史接口对照见[旧版仓储说明](https://github.com/oai404iao/ai_gateway/blob/d6a69b2/docs/development/persistence-interfaces.md)。
