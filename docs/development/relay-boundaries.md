# 网关与供应商的转发边界

> 状态：当前。

客户端操作决定请求校验和选路。接入决定上游地址、供应商和超时。凭证决定出站代理，也可覆盖系统默认的 Go/Rust 传输。普通字段差异用[受限变换](transform-dsl.md)处理。认证、隐私和协议解析由[内置供应商](connector-plugins.md)实现。

## 候选与派发

[逻辑请求](architecture.md#从请求到上游)通过财务准入后，各次尝试共用请求 UUID。每次都从过滤后的原始请求开始，经 `internal/pipeline` 依次执行 QuickJS `request`、URP 跨协议转换（若源与目标操作不同）、模板与能力 DSL 覆写、QuickJS `wire` 和元数据过滤。[派发器](../../internal/relay/dispatch.go)把完整渠道请求保存在 `q.out`，供[计价](../../internal/relay/finish.go)匹配请求倍率。后续会话身份映射、供应商专用改写和 WS 增量裁剪不改变这份输入。

网关复核目标和请求头，取得本次派发许可后才交给传输。配置代理时不能因连接失败改用直连。

HTTP 准备阶段遇到候选不可用（`provider.ErrUnavailable`）或无法保留请求语义（`*urp.Unsupported`）时，[重试策略](../../internal/relay/retry.go)允许在会话约束内改选同一规则的其他候选，不消耗发送重试预算。转换失败且没有其他可用候选时返回 `400 unsupported_conversion`。请求脚本执行失败不改选。

普通 HTTP 确认未发送或收到配置允许重试的错误状态码时，还要检查供应商策略、请求体能否回放、会话绑定和剩余预算。按状态码重试可能导致上游重复收费。

发送结果未知、已向客户端提交响应、进入断连收尾或已开始写入 WS 续接请求（`createStarted`）后，不再换路。图片和 Codex 请求派发后不自动重发。WS 续接必须命中原上游连接、授权身份与请求上下文，见[连接池](../../internal/ws/pool.go)。

## 响应处理顺序

1. [HTTP 转发器](../../internal/relay/delivery.go)在提交下游响应头前移除不应转发的头并执行响应头规则。正文按上游的内容编码解码，供应商的[观测器](usage-normalization.md)先读取未经显示变换的字节。
2. [展示层](../../internal/upstream/presentation.go)按完整 SSE 事件执行规则，在支持的 Responses 输出中移除 `usage.attribution`。[WebSocket](../../internal/ws/relay.go) 先观察上游消息，再执行事件变换。变换必须保留事件类型和响应身份。网关不把展示结果送回观测器。
3. SSE 成功终态通过变换并写给客户端后，无需等待上游 EOF。流中断时不能合成完成事件。展示变换失败会影响交付结果，但不会改写已观察到的用量。用量缺失也不能把合法响应改成协议错误。见[计量与结算](independent-metering.md)。

## 验证

```sh
go test ./internal/transform ./internal/upstream ./internal/ws ./internal/relay
```

可选 Rust 传输的测试见[传输验收](connector-plugins.md#验收边界)。
