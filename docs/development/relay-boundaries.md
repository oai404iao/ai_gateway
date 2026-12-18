# 网关与连接器的转发边界

> 状态：当前。旧版同进程方案见[历史决策](../adr/connector-host-boundary.md)。

客户端操作决定请求校验、权限和选路。接入决定上游地址、代理和连接器。普通 OpenAI 兼容上游使用 `general`。字段差异优先使用[受限变换](transform-dsl.md)。Codex 的身份、隐私和供应商协议由[外部连接器](connector-plugins.md)实现，不在 Go 中复制一套规则。

## 逻辑请求

[HTTP 入口](../../internal/relay/forward.go) 与 [WS 入口](../../internal/relay/websocket.go) 使用同一个[路由快照](../../internal/routing/snapshot.go)。网关先验证 Key、权限和限额，再筛选请求字段。按模型校验 `service_tier` 后才能写入意图和确定价格。未能持久预留终态空间时，网关拒绝请求，不派发给上游。

## 候选与派发

每次尝试都从过滤后的原始请求开始。网关写入候选的上游模型，应用模板和能力覆盖。`general` 由 Go 直接发出请求。Codex 使用私有连接传输请求、授权目标和凭证，由 Rust 完成最终适配并连接上游。配置代理时不能因代理连接失败而改用直连。

普通 HTTP 只有在向客户端提交响应前才能按策略改选候选。所有尝试共用逻辑请求 UUID。图片请求和 Codex 请求不自动重发。WS 每条 `response.create` 重新验证权限。续接必须命中原来的上游连接、授权身份与请求上下文，不能只按模型复用。详见[连接池](../../internal/ws/pool.go)。

## 响应和计费

[观测器](usage-normalization.md) 读取显示变换前的内容。[响应处理](connector-response-adapters.md) 不能改变计量事实。SSE 的成功终态通过变换并写给客户端后即可记录，不必等待 EOF。上游稍后断开不会覆盖已记录的成功终态。计量、结算与日志查询的提交边界见[日志耐久化](request-log-durability.md)。
