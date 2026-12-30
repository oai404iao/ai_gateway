# 网关与供应商的转发边界

> 状态：当前。

客户端操作决定请求校验和选路。接入决定上游地址、供应商和超时。凭证决定出站代理，也可覆盖系统默认的 Go/Rust 传输。普通字段差异用[受限变换](transform-dsl.md)处理。认证、隐私和协议解析由[内置供应商](connector-plugins.md)实现。

## 候选与派发

[逻辑请求](architecture.md#从请求到上游)通过财务准入后，各次尝试共用请求 UUID。每次都从过滤后的原始请求开始，写入候选的上游模型，依次应用模板和能力覆盖。供应商准备请求，网关[复核目标和请求头](../../internal/relay/dispatch.go)，取得本次派发许可后才交给传输。配置代理时不能因连接失败改用直连。

[重试策略](../../internal/relay/retry.go)区分准备失败、确认未发送、发送结果未知和收到响应。准备阶段只有明确判定候选不可用（`provider.ErrUnavailable`）时，才可另选候选，不消耗发送预算。普通 HTTP 确认未发送或收到配置允许重试的错误状态码时，还要检查供应商策略、请求体能否回放、会话绑定和剩余预算。按状态码重试可能导致上游重复收费。

发送结果未知、已向客户端提交响应或进入断连收尾后，不再换路。图片和 Codex 请求派发后不自动重发。WS 续接必须命中原上游连接、授权身份与请求上下文，见[连接池](../../internal/ws/pool.go)。

## 响应处理顺序

1. [HTTP 转发器](../../internal/relay/delivery.go)在提交下游响应头前移除不应转发的头并执行响应头规则。正文按上游的内容编码解码，供应商的[观测器](usage-normalization.md)先读取未经显示变换的字节。
2. [展示层](../../internal/upstream/presentation.go)按完整 SSE 事件执行规则，在支持的 Responses 输出中移除 `usage.attribution`。[WebSocket](../../internal/ws/relay.go) 先观察上游消息，再执行事件变换。变换必须保留事件类型和响应身份。网关不把展示结果送回观测器。
3. SSE 成功终态通过变换并写给客户端后，无需等待上游 EOF。流中断时不能合成完成事件。展示变换失败会影响交付结果，但不会改写已观察到的用量。用量缺失也不能把合法响应改成协议错误。见[计量与结算](independent-metering.md)。

## 验证

```sh
go test ./internal/transform ./internal/upstream ./internal/ws ./internal/relay
```

可选 Rust 传输的测试见[传输验收](connector-plugins.md#验收边界)。
