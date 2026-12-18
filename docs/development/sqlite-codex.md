# SQLite Codex 仓储与维护操作

> 状态：当前。Go 负责存储，Rust 子进程负责供应商协议及网络。

## 凭证、额度与费用

`codex_oauth_credentials.channel_id` 保存凭证 ID，不是逻辑渠道 ID。凭证、令牌和额度共享该身份。渠道改绑不移动历史费用。展示窗口费用时按请求时的凭证 ID 读取计量事实，主次窗口重叠时不能把费用相加。

[凭证写入](../../internal/credentialwrite/)处理导入、导出、更新、批量与删除。[OAuth](../../internal/oauth/)处理授权、令牌刷新及额度操作。维护使用凭证的代理，转发使用接入的代理。不能在日志或审计里记录令牌、代理密码或完整回调地址。

## 不跨 HTTP 持有写事务

[维护器](../../internal/oauth/refresh.go)按凭证 ID 排斥进程内并发操作，核对 generation、目标范围和代理。刷新调用前先将 `reauth_required` 设为真，写入 `refresh_uncertain`。调用子进程时不持有数据库事务。

成功后按凭证 ID、预期 generation 和不确定标记更新令牌，增加 generation 并清除标记。若已明确没有派发，维护器可以恢复原凭证状态。已改变的 generation 不能被迟到结果覆盖。SQLite 受时钟约束的更新使用 `ag_now()`。

## 未知结果的恢复边界

- 刷新响应丢失时，旧令牌可能已经失效。不要重新发送，需重新授权或导入有效令牌。
- 手动重置额度前记录审计请求。成功后在同一事务保存结果与审计。未知结果须保留关联 ID 并核对供应商证据。进程内互斥不能保证跨进程只执行一次。
- 原 Rust 实例遗留的 `_gateway_codex_operations` 非空时，服务拒绝启动。用旧版证据离线核对，不要删除行来绕过检查。

## 验证

```sh
go test -count=1 -race ./internal/oauth ./internal/credentialwrite ./internal/quota
OAUTH_TEST_POSTGRES=1 go test -count=1 ./internal/oauth
```

第二条命令需要本地 Docker 和隔离 PostgreSQL 镜像。模拟授权与刷新不证明真实令牌可用。相关说明见[连接器](connector-plugins.md)、[文件所有权](sqlite-lifecycle.md)与[旧版维护记录](https://github.com/oai404iao/ai_gateway/blob/d6a69b2/docs/development/sqlite-codex.md)。
